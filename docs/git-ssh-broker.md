# git-ssh-broker

`git-ssh-broker` (`modules/apps/git-ssh-broker/`, Go source in `src/`, package
`.#git-ssh-broker`) gives the sandboxes git over SSH and commit signing without
an SSH key or the host's ssh-agent inside them. One broker runs on the host per
session and serves two sockets mounted into the container. It is hand-written
on the Go standard library only, so every line between a sandbox and the
1Password SSH keys can be audited. It logs to
`~/.local/state/claude-sandbox.log`.

Options (`programs.gitSshBroker.*`): `signingKeys`, `rewritableBranches`
(default `feature/*`) and `identityEmails` (default the `hostConfig.git`
emails). Login keys aren't Nix config: `sandbox-proxy ssh-login` keeps them
(see Login keys).

## Git socket

The sandbox's `GIT_SSH_COMMAND` is `git-ssh-broker client` (with
`GIT_SSH_VARIANT=ssh`, socket from `GIT_SSH_BROKER_SOCKET`). It forwards git's
transport command only: `git-upload-pack`, `git-receive-pack`,
`git-upload-archive`, and `git-lfs-authenticate <repo> download|upload` (git-lfs
gets an HTTPS token over SSH, then talks to the LFS endpoint itself through the
sandbox's network; `lfs.sshtransfer=never` keeps it off the pure-SSH
`git-lfs-transfer`, which isn't brokered). The broker checks host and repo path, runs the host's own
ssh (`~/.ssh/config`, the 1Password agent) and relays the stream.

- **Hosts.** GitHub and Bitbucket Cloud, plus their port-443 alternatives
  (`ssh.github.com`, `ssh.bitbucket.org`, `altssh.bitbucket.org`), as `git@`
  (`defaultHosts`; `--allow-host` replaces the list).
- **Repo paths** must look like `owner/repo(.git)` with an optional leading `/`;
  `.` and `..` components are refused, so a request can't reach other paths on
  the remote (`repoPathRe`).
- **No ssh options pass through.** Only the checked host, port and command reach
  ssh, which runs with `-x -T -a`, `BatchMode` and `ClearAllForwardings`, so the
  sandbox can't inject `ProxyCommand` or forwarding (`sshArgs`).
- **Bounded input.** Frames and the request line are capped at 1 MiB, agent
  messages at 256 KiB, the held push commands at 16 MiB, so a bad peer can't
  make the broker allocate without limit.

### Push owners

A push (`git-receive-pack`, and `git-lfs-authenticate <repo> upload`) only goes
to an address under a push owner: `git@<host>:<owner>` or
`git@<host>:<owner>/<repo>`, one `--push-owner` each (`pushPolicy`). The host
must be the one named (`ssh.bitbucket.org` does not cover `bitbucket.org`), the
owner matches whole and without regard to case, and with no push owner every
push is refused. Fetches are not limited by owner. The refusal names the
allowed owners and happens before ssh starts.

Push owners aren't Nix config and no address is in this repo: they live in
`~/.config/sandbox-proxy/push-owners.json` on the host, which no sandbox can
read or write, managed with `sandbox-proxy push-owner add
git@<host>:<owner>`, `remove` and `list`. Each launch reads them with
`sandbox-proxy sandbox-push-owners`; a running sandbox keeps its list until
restarted.

### Remote guard (Claude)

`git-ssh-broker claude-hook --push-owners <file>` is a Claude Code `PreToolUse`
hook for `Bash`, set in the sandbox's managed settings, which no other settings
file can lift. The launcher mounts the launch's push owners read-only at
`/etc/claude-code/push-owners`. The hook refuses (exit 2, with the allowed
owners) a command that points a remote at, or pushes straight to, a network
address outside them (`remoteAddresses`): `git remote add`, `git remote
set-url`, `jj git remote add|set-url`, a `remote.<name>.url` or `pushurl`
config value, a `url.<base>.insteadOf` rewrite, and `git push <address>` or
`--repo`. An address built from a variable or a substitution is refused too,
since it can't be checked. A local path or `file://` remote is allowed (it
leaves the machine through no push), as is every command that names a remote
by its name. The hook is a guard that makes Claude stop and ask, not the lock:
a session can still write `.git/config` by hand, and the broker then refuses
the push.

### Push checks

`pushFilter` holds back `git-receive-pack`'s ref-update commands (up to the
first flush), checks each, and only then lets them through. A push is refused
as a whole if any update (`checkUpdate`):

- deletes a branch or tag (including a `:branch` refspec),
- moves a tag,
- is not a fast-forward (`--force`, `--force-with-lease`, `+refspec`),

except a rewrite of a `rewritableBranches` branch whose old commit is in the
client's repo and where every dropped commit (`git rev-list old ^new`) has an
`identityEmails` address as both author and committer (case-insensitive). That
lets an agent rebase its own ticket branch after a conflict; everything else
stays a manual step on the host. With no emails no rewrite is allowed.
Unknown commands and push certificates are refused rather than passed
unchecked. On a refusal the ssh process is killed: nothing reached the remote,
and `receive-pack` stops waiting for input.

- Branch globs are `path.Match` over the name after `refs/heads/`: `*` and `?`
  never cross `/`, so `feature/*` matches `feature/x` but not `feature/x/y`.
- `--force` and `--force-with-lease` are the same push on the wire (the lease is
  compared atomically on the remote), so the broker can't check a lease.
- The client's repository is never used as a git dir: its config, hooks,
  replace refs and grafts could lie or run code on the host. A throwaway bare
  repo reads only its object store (`objectStore`), with
  `GIT_NO_REPLACE_OBJECTS`, `GIT_NO_LAZY_FETCH`, no global or system config and
  `core.commitGraph=false` (commit-graph files hold parents too).
- git doesn't re-hash objects it reads, so a forged object could lie about
  parents and authors. `verify` copies every commit reachable from old and new
  through `pack-objects | index-pack` (naming each by its content hash) into a
  broker-owned repo and answers from it alone; a forged commit is missing there
  and the push is refused.

## Agent socket

The sandbox's `SSH_AUTH_SOCK` is a filtering ssh-agent in front of the host's
(`signingAgent`). It lists only `signingKeys` and signs only SSHSIG blobs in the
`git` namespace (what `ssh-keygen -Y sign -n git` sends). An SSH login's sign
request starts with a session id, never the SSHSIG magic, so logins are refused,
as is every other agent request.

### Login keys

Login keys (`--login-key`) are listed too and signed for without any check, so
the sandbox's own `ssh` can log in with them (to dev environments, without a
password). They live outside Nix, in `~/.config/sandbox-proxy/ssh-login-keys.json`
(public keys only), managed with `sandbox-proxy ssh-login add <name> --file
<key.pub>` or `--op-item <1Password SSH key item>` (its `public key` field),
`remove` and `list`; each launch writes them to its temp dir with
`sandbox-proxy sandbox-ssh-login-keys` and passes them to the broker.
`SANDBOX_LOGIN_KEYS` (colon-separated `.pub` paths) replaces that list for one
launch. The
agent only sees a session id, not the host, so it can't limit where a login
goes: a login key reaches every host that accepts it, and can be forwarded on
from there with `ssh -A`. Keep these keys scoped to dev hosts and out of
`signingKeys` and off your git hosts. With login keys the launcher mounts
`~/.ssh/known_hosts` read-only, so a host you haven't connected to from the
host machine fails verification until you do. The sandbox runs as root with
home `/root`, and `ssh` takes its home from the passwd entry, not `$HOME`, so
the launcher mounts a generated `/etc/ssh/ssh_config` that points
`UserKnownHostsFile` at that mount and sets `User` to your host user name.
Your `~/.ssh/config` isn't mounted: a host alias or another user goes on the
command line (`ssh other@host`).

## Residual risk

Anything in a sandbox can push (non-force, or rewriting your own commits on a
rewritable branch) to any repo of a push owner your keys reach, and sign
commits as you. HTTPS remotes don't pass the broker: the sandboxes get no git
HTTPS credentials, and only the Claude hook refuses such a remote. With
login keys it can also log in to, and run anything on, every host those keys
open.
1Password still asks to approve the broker's use of the keys.

## Tests

The Go tests push through the broker with real git and sign through a real
ssh-agent; `nix build .#git-ssh-broker` runs them. The launcher's socket cases
in `claude-sandbox-test.sh` run against the real binary.

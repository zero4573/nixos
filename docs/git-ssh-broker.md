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
emails). Login keys aren't Nix config: `sandbox-proxy login-key` keeps them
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
`~/.config/sandbox-proxy/allow.json`, key `push` on the host, which no sandbox can
read or write, managed with `sandbox-proxy allow push add
git@<host>:<owner>`, `remove` and `list`. Each launch reads them with
`sandbox-proxy allow push list`; a running sandbox keeps its list until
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
since it can't be checked. A local path or `file://` remote may be added (it
is fetched from), but never pushed to: a push goes over ssh to a push owner or
is refused.

A push that names a remote, or none, is resolved before it runs (`checkPush`):
the hook finds the repository from the call's working directory, a `cd`
earlier in the command and `git -C` (`jj -R`), and asks git for the push URLs
(`git remote get-url --push --all`, so `pushurl` and `insteadOf` rewrites are
applied) of the named remote, or of every remote when none is named. `origin`
is resolved like any other name. One URL outside the push owners, or not ssh,
refuses the push; so does a named remote the repository does not have at that
moment (a command that writes the remote and pushes in one line), and a
directory built from a variable. `jj git push` is resolved the same way, in a
jj repository without `.git` through `.jj/repo/store`. A directory that is no
repository is let through: git fails there itself.

The hook is a guard that makes Claude stop and ask, not the lock: a push
started by a script file or by another tool is not seen, and nothing stops a
push over HTTPS to a server that accepts anyone but the container's network.

### Foreign remotes at launch

`git-ssh-broker check-remotes --push-owners <file> <.git>...` prints, one per
line and tab-separated, the repository, remote and URL of every push target
outside the push owners or not ssh, read from each repository's own config
file (`git config --file`, so nothing of the repository is run and a worktree's
`.git` file is followed to the main config). A `url.<base>.insteadOf` rewrite
to such a place is listed as `(URL rewrite)`. The launcher runs it on the host
over every git directory it mounts read-write, when push owners are set: each
line is a launch warning, and together they are one critical desktop
notification that does not expire (`notify-send -u critical -t 0`). The launch
goes on: it is detection of a remote planted earlier (or by Kiro, which has no
hook), not a block. Remove the remote, or allow its owner with
`sandbox-proxy allow push add`.

## Residual risk

Anything in a sandbox can push (non-force, or rewriting your own commits on a
rewritable branch) to any repo of a push owner your keys reach, and sign
commits as you. HTTPS remotes don't pass the broker: the sandboxes get no git
HTTPS credentials, and only the Claude hook refuses such a remote or push;
an HTTPS server that accepts anyone is stopped by nothing in a Kiro session. With
login keys it can also log in to, and run anything on, every host those keys
open.
1Password still asks to approve the broker's use of the keys.

## Tests

The Go tests push through the broker with real git and sign through a real
ssh-agent; `nix build .#git-ssh-broker` runs them. The launcher's socket cases
in `claude-sandbox-test.sh` run against the real binary.

# egress-guard

The forward proxy a sandbox's outbound HTTP and HTTPS will go through
(`modules/apps/sandbox-proxy/egress-guard/`, Go, standard library only). It
exists so that a page or a tool result that talks an agent into copying a
repository out (a `git push` to an HTTPS remote, an upload with `curl`) finds
no way to send it. A session is behind it when launched with
`SANDBOX_EGRESS=enforce` (or `log`), or always with
`programs.claudeSandbox.egress`; the default is `off`.

## A guarded session

| What the launcher does | Why |
| --- | --- |
| `sandbox-proxy start egress`, and the pod joins `sandbox-egress` only | the internal network has no route out and no outside DNS: what ignores the proxy fails, it does not leak |
| `HTTPS_PROXY`, `HTTP_PROXY` (both cases) = `sandbox-proxy sandbox-egress-proxy`, set after the passed-through variables | `log` uses the port that refuses nothing |
| `NO_PROXY` = localhost, registry-proxy, mcp-proxy, egress-guard, the Artifactory host | packages and MCP servers keep going through their own proxies, which hold the credentials |
| the CA bundle plus the guard's authority replaces the bundle (`SSL_CERT_FILE`, `/etc/ssl/certs`, `/etc/pki`, `NODE_EXTRA_CA_CERTS`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `REQUESTS_CA_BUNDLE`, `NIX_SSL_CERT_FILE`) | the guard decrypts HTTPS to see the method |
| `DISABLE_TELEMETRY=1`, `DISABLE_ERROR_REPORTING=1` | Claude Code's own telemetry and error reports are POSTs the guard would refuse on every run |
| `SANDBOX_PORTS` are published by a container `<pod>-ports` (`sandbox-proxy port-relay`, the guard binary's `relay`) on `sandbox-egress-out` and `sandbox-egress` | a pod on an internal network cannot publish ports; the relay forwards host connections to the same port of the pod and is removed with it |

claude-sandbox sessions are enforced by default (`programs.claudeSandbox.egress`)
and kiro-sandbox sessions are in `log` (`programs.kiroSandbox.egress`);
`SANDBOX_EGRESS=off|log|enforce` at launch overrides either. To find what a
tool needs, start with `SANDBOX_EGRESS=log`, work as usual, then read what `enforce` would
have refused: `podman logs egress-guard | jq -r 'select(.action == "would-deny") | .host' | sort | uniq -c`.
Add a host that is needed with `sandbox-proxy egress-allow add <host>`; it
applies at once.

### A refusal reaches the agent

Most tools print only `403 Forbidden` and drop the body that says why. So the
guard keeps what it refused for each session (by the pod's address on
`sandbox-egress`, at most 50 distinct method, host and rule per session, in
memory) and hands it out once at `http://egress-guard:3128/refusals`, to the
session that was refused and no other.

A managed Claude hook (`egress-guard claude-hook`, after every Bash call,
`PostToolUse` and `PostToolUseFailure`) asks for it in an `enforce` session and
adds what was refused to the agent's context: the request, the command the
user runs on the host to allow it (`sandbox-proxy egress-allow add <host>`,
and for a forge `sandbox-proxy push-owner add git@<host>:<owner>` first), and
that the agent stops and asks instead of retrying or finding another route.
The 403 body says the same, for a tool that prints it.

- A session's sub-agents and background commands share its address: a refusal
  is reported after the next Bash call of any of them, not always the one
  that caused it.
- `quietHosts` are refused and logged but not reported: Claude Code's Datadog
  intake hosts and `mcp-proxy.anthropic.com`, which no command of the agent
  asked for.
- A `log` session is told nothing, since nothing fails. Kiro has no hook and
  sees only the 403 body.
- A rule change restarts the guard, which forgets what it had not reported.

Known gaps of a guarded session:

- Java ignores `HTTPS_PROXY` and has its own trust store: Maven and Gradle
  reach Artifactory through registry-proxy as before, and nothing else (the
  Gradle plugin portal, a wrapper download from services.gradle.org).
- Containers started inside the session get the proxy variables from podman
  but not the authority: an HTTPS download in a `podman build` fails its
  certificate check unless the Containerfile adds the CA.
- Claude's claude.ai connectors (`mcp-proxy.anthropic.com`) and telemetry are
  refused, as any POST is. `sandbox-proxy egress-allow add
  mcp-proxy.anthropic.com` allows the connectors, and with them whatever they
  can send.
- Kiro's endpoints are not built in: run it with `log` first and allow the
  exact hosts it posts to, not `*.amazonaws.com`.
- Chromium (Playwright) is not set up for the proxy.

## How it is run

`sandbox-proxy start egress` starts the container `egress-guard` (the binary
mounted into the caddy image, as mcp-guard is) on two podman networks:

| Network | Kind | Who is on it |
| --- | --- | --- |
| `sandbox-egress` (172.30.97.0/24) | `--internal`: no route out, no outside DNS | a guarded sandbox (its only network), egress-guard, registry-proxy, mcp-proxy |
| `sandbox-egress-out` (172.30.96.0/24) | ordinary | egress-guard alone: its way out |

registry-proxy and mcp-proxy join `sandbox-egress` beside their own networks
on every start, so a guarded sandbox reaches packages and MCP servers by the
same names without the guard (`sandbox-extra-host --egress` gives
registry-proxy's address there). The guard listens on `:3128` (enforcing,
`sandbox-proxy sandbox-egress-proxy`) and `:3129` (log only,
`sandbox-egress-proxy log`), so one session can run in log-only mode beside
enforced ones.

Its config is generated at each start (`$XDG_RUNTIME_DIR/sandbox-proxy/egress-guard.json`)
and a change recreates the container. `egress-allow add|remove` and
`push-owner add|remove` do that themselves when the guard is running, so a
rule applies to running sandboxes at once; the restart closes the connections
open through the guard (a session's request in flight fails and is retried),
and an unchanged list restarts nothing:

- `fullAccess`: the hosts Claude Code signs in and talks to
  (`api.anthropic.com`, `console.anthropic.com`, `platform.claude.com`,
  `claude.ai`) and the user's list, `sandbox-proxy egress-allow add|remove|list
  <host|*.domain>` (`~/.config/sandbox-proxy/egress-allow.json`).
- `pathAccess`: one entry per push owner (`sandbox-proxy push-owner`), so
  `git@github.com:zero4573` also allows every method under
  `https://github.com/zero4573/`; `ssh.bitbucket.org` maps to `bitbucket.org`.
- `gitFetchHosts`: github.com, gitlab.com, bitbucket.org and the push owners'
  hosts.
- `quietHosts`: the hosts whose refusals are not reported to the session.

Artifactory and the MCP upstreams need no entry: a sandbox reaches them
through registry-proxy and mcp-proxy, which hold their credentials. The
authority (`sandbox-proxy sandbox-egress-ca`, created once in
`~/.local/share/sandbox-proxy/egress-ca/`) has its key readable by the user
only and mounted into the guard container alone.

## What it forwards

| Request | Outcome |
| --- | --- |
| any method to a `fullAccess` host (`api.anthropic.com`, `*.timeplay.me`) | `CONNECT` is tunnelled untouched: no decryption, the client sees the site's own certificate |
| any method under a `pathAccess` entry (`github.com/zero4573`) | forwarded; the entry is a host and a whole path component, so `github.com/zero4573x` and another host are outside it |
| `POST .../git-upload-pack` with git's content type to a `gitFetchHosts` host | forwarded, so `git clone` and `git fetch` over HTTPS work from the forges |
| `GET` and `HEAD` to anywhere | forwarded when it has no body, is no connection upgrade, and its URL and headers are under `maxUrlBytes` (4096) and `maxHeaderBytes` (16384) |
| anything else | 403 naming `sandbox-proxy egress-allow add <host>`, nothing reaches the site, and the session is told (above) |

A `*.domain` entry covers every subdomain and not the domain itself. A path
that holds `;`, `\`, `..` or an encoded dot, slash, backslash, semicolon or
percent matches no `pathAccess` entry and no git fetch.

HTTPS to a host without full access is decrypted: the guard answers the
`CONNECT`, serves a certificate for that host signed by its own authority
(`egress-guard init-ca <dir>` writes `ca.crt` and `ca.key` once), reads the
request, and makes its own verified connection to the site. The `Host` it
sends is the one the client asked the proxy for, whatever the inner request
says. The client side speaks HTTP/1.1 only; a client that needs HTTP/2 end to
end (gRPC) or pins certificates works only with a full-access host.

Every request is one JSON line on stdout: `action` (`allow`, `deny`,
`would-deny`, `tunnel`, `error`), `rule`, `method`, `host`, `path` (no query,
at most 200 bytes) and the `reason` of a refusal. On the log-only port (`logOnlyListen`)
nothing is refused: what would be is forwarded and logged as `would-deny`, to
find what a session needs before the rules are enforced
(`podman logs egress-guard | grep would-deny`).

## What it does not stop

- A `GET` still carries data out in its URL and headers, 20 kB a request at
  the default limits. The log shows it; the limits make it slow, not
  impossible.
- A full-access host is trusted whole: every method, and whatever shares its
  CDN behind the same certificate.
- A git forge in `gitFetchHosts` receives the body of a fetch request. It is
  not readable by another account there, which is why only forges are listed.
- Traffic that does not go through the proxy. The guard is a lock only once
  the sandbox's networks have no other route out.

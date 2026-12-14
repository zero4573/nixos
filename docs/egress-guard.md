# egress-guard

The guard a sandbox's outbound traffic goes to
(`modules/apps/sandbox-proxy/egress-guard/`, Go, standard library only). It
exists so that a page or a tool result that talks an agent into copying a
repository out (a `git push` to an HTTPS remote, an upload with `curl`) finds
no way to send it. A session is behind it when launched with
`SANDBOX_EGRESS=enforce` (or `log`), or always with
`programs.claudeSandbox.egress`; the default is `off`.

The guard is the session's DNS server. It answers every name with its own
address, so every connection to port 80 or 443 reaches it, whatever the
program does with proxy variables, and it learns the destination from the
request itself: the server name of the TLS hello, or the HTTP `Host`.

## A guarded session

| What the launcher does | Why |
| --- | --- |
| `sandbox-proxy start egress`, and the pod joins `sandbox-egress` only, with `--dns <guard> --dns-search .` | the internal network has no route out and podman's DNS is off on it, so the guard's answers are the only ones; with no search domain, `registry-proxy` is asked as it is |
| `HTTPS_PROXY`, `HTTP_PROXY`, `ALL_PROXY` (both cases) set empty, after the passed-through variables | traffic reaches the guard by its names; a proxy named in a passed-through variable would resolve to the guard too, and the guard speaks no proxy protocol |
| `SANDBOX_EGRESS_GUARD=http://<guard>` | where the Claude hook asks what was refused |
| the CA bundle plus the guard's authority replaces the bundle (`SSL_CERT_FILE`, `/etc/ssl/certs`, `/etc/pki`, `NODE_EXTRA_CA_CERTS`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `REQUESTS_CA_BUNDLE`, `NIX_SSL_CERT_FILE`) | the guard decrypts HTTPS to see the method |
| the nested podman's `containers.conf` mounts that bundle at `/run/sandbox-egress/ca-bundle.crt` in every container, and sets `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `REQUESTS_CA_BUNDLE` and `PIP_CERT` to it | containers started in the session resolve with the session's DNS, so they reach the guard too. The image's own bundle is left alone: a file mounted over it makes `update-ca-certificates` (and so `apt-get install ca-certificates`) fail with "Resource busy" |
| `DISABLE_TELEMETRY=1`, `DISABLE_ERROR_REPORTING=1` | Claude Code's own telemetry and error reports are POSTs the guard would refuse on every run |
| `SANDBOX_PORTS` are published by a container `<pod>-ports` (`sandbox-proxy sandbox-port-relay`, the guard binary's `relay`) on `sandbox-egress-out` and `sandbox-egress` | a pod on an internal network cannot publish ports; the pod is started first, and the relay forwards host connections to the same port of the pod's address there, and is removed with it |

claude-sandbox sessions are enforced by default (`programs.claudeSandbox.egress`)
and kiro-sandbox sessions are in `log` (`programs.kiroSandbox.egress`);
`SANDBOX_EGRESS=off|log|enforce` at launch overrides either. To find what a
tool needs, start with `SANDBOX_EGRESS=log`, work as usual, then read what `enforce` would
have refused: `podman logs egress-guard-log | jq -r 'select(.action == "would-deny") | .host' | sort | uniq -c`.
Add a host that is needed with `sandbox-proxy allow web add <host>`; it
applies at once.

### A refusal reaches the agent

Most tools print only `403 Forbidden` and drop the body that says why. So the
guard keeps what it refused for each session (by the pod's address on
`sandbox-egress`, at most 50 distinct method, host and rule per session, in
memory) and hands it out once at `http://172.30.97.2/refusals`
(`SANDBOX_EGRESS_GUARD`), to the session that was refused and no other. Only a
request to the guard's own address gets it; `/refusals` of any other host is
forwarded like any request.

A managed Claude hook (`egress-guard claude-hook`, after every Bash call,
`PostToolUse` and `PostToolUseFailure`) asks for it in an `enforce` session and
adds what was refused to the agent's context: the request, the command the
user runs on the host to allow it (`sandbox-proxy allow web add <host>`,
and for a forge `sandbox-proxy allow push add git@<host>:<owner>` first), and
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
- A rule change restarts the guards, which forget what they had not reported.

Known gaps of a guarded session:

- Only ports 80 and 443 lead anywhere, plus `ssh` to the hosts of
  `sandbox-proxy allow ssh` (below). A connection to another port (a database
  on 5432) reaches the guard's address and is refused; one to a typed address
  is routed to the guard and dropped there.
- Java and Chromium (Playwright) reach the guard, but trust only their own
  stores: a host the guard decrypts fails their certificate check (the Gradle
  plugin portal, a wrapper download from services.gradle.org), while
  full-access hosts work. Maven and Gradle reach Artifactory through
  registry-proxy as before.
- A `podman build` step sees the bundle at `/run/sandbox-egress/ca-bundle.crt`
  but not the variables, which podman gives only to `podman run`: an HTTPS
  download in a `RUN` step needs `SSL_CERT_FILE=/run/sandbox-egress/ca-bundle.crt`
  (or the tool's own option) in front of it. Plain HTTP, as apt's Debian
  mirrors use, works.
- A TLS hello that names no server is closed. Names get no IPv6 answer, and
  HTTP/3 has no way out, so clients use HTTP/1.1 or HTTP/2 over TCP.
- Claude's claude.ai connectors (`mcp-proxy.anthropic.com`) and telemetry are
  refused, as any POST is. `sandbox-proxy allow web add
  mcp-proxy.anthropic.com` allows the connectors, and with them whatever they
  can send.
- Kiro's endpoints are not built in: run it with `log` first and allow the
  exact hosts it posts to, not `*.amazonaws.com`.

## How it is run

`sandbox-proxy start egress` starts two containers from the same binary and
rules (the binary mounted into the caddy image, as mcp-guard is):
`egress-guard` at 172.30.97.2 enforces, and `egress-guard-log` at 172.30.97.5
refuses nothing. `sandbox-proxy sandbox-egress-guard [log]` prints the address;
a session picks a guard by its DNS server, so one session can run in log-only
mode beside enforced ones.

| Network | Kind | Who is on it |
| --- | --- | --- |
| `sandbox-egress` (172.30.97.0/24) | `--internal --disable-dns`, leasing from .128: no route out, no DNS but the guard's | guarded sandboxes, both guards, registry-proxy (.3), mcp-proxy (.4), registry-cache (.6) |
| `sandbox-egress-out` (172.30.96.0/24) | ordinary | the guards alone: their way out |

The containers below .128 are pinned to their addresses, which hold across
restarts. registry-proxy, registry-cache and mcp-proxy join `sandbox-egress`
beside their own networks on every start, so a guarded sandbox reaches
packages, images and MCP servers by the same names without the guard. The
Artifactory host is mapped to registry-proxy by the pod's `--add-host`
(`sandbox-extra-host --egress`). A `sandbox-egress` created with other
settings is removed and recreated by the next `sandbox-proxy start`, which
stops with a message while a sandbox still uses it.

Each guard listens on `:53` (UDP and TCP), `:80` and `:443`. It also answers for
every address that reaches it from `sandbox-egress`: its container (with
`NET_ADMIN`) routes every destination arriving on that interface to itself
(`ip rule add iif <dev> lookup 100`, `local 0.0.0.0/0 dev lo table 100`), and
`anyAddress` makes the `:80` and `:443` listeners `IP_TRANSPARENT`, without
which the kernel refuses to answer from an address that is not its own.
`net.ipv4.conf.all.arp_ignore=1` keeps each guard answering ARP for its own
address only: with every address local, both guards would claim every address
on `sandbox-egress`, and a sandbox could take the log guard for its enforcing
one. A
guarded sandbox's setup routes its default through its guard
(`ip route replace default via <guard>`; `claude-sandbox-self-check` reports
it), so HTTP and HTTPS to a typed address reach the guard like a name does: the
`Host` header names the address, and a TLS hello that names no server is
taken for the address the client connected to. Its DNS answers
every A question with the guard's own address, except `localNames`
(registry-proxy, registry-cache and mcp-proxy, with their addresses above),
answers AAAA and every other type with no records, and asks no other server,
so a name it is asked carries nothing out.

Their config is generated at each start
(`$XDG_RUNTIME_DIR/sandbox-proxy/egress-guard.json` and `egress-guard-log.json`,
which differ in `address` and `logOnly`) and a change recreates the containers.
`allow web|ssh|push add|remove` do that themselves when
the guards are running, so a rule applies to running sandboxes at once; the
restart closes the connections open through a guard (a session's request in
flight fails and is retried), and an unchanged list restarts nothing:

- `fullAccess`: the hosts Claude Code signs in and talks to
  (`api.anthropic.com`, `console.anthropic.com`, `platform.claude.com`,
  `claude.ai`) and the user's list, `sandbox-proxy allow web add|remove|list
  <host|*.domain|address[/prefix]>` (`~/.config/sandbox-proxy/allow.json`, key
  `web`). An address or an address range (`10.20.98.15`, `10.20.0.0/16`) admits
  a typed address inside it, and a host name one of whose addresses is inside
  it: the guard resolves the name, and dials the address it checked.
- `pathAccess`: one entry per push owner (`sandbox-proxy allow push`), so
  `git@github.com:zero4573` also allows every method under
  `https://github.com/zero4573/`; `ssh.bitbucket.org` maps to `bitbucket.org`.
- `gitFetchHosts`: github.com, gitlab.com, bitbucket.org and the push owners'
  hosts.
- `quietHosts`: the hosts whose refusals are not reported to the session.
- `sshAccess`: the hosts a guarded sandbox may open ssh to, `sandbox-proxy
  allow ssh add|remove|list <host|*.domain|address[/prefix]>` (key `ssh`). The sandbox's
  `/etc/ssh/ssh_config` (written when login keys exist) sets `ProxyCommand
  egress-guard connect %h %p`, which asks the guard's `:80` listener for
  `CONNECT <host>:22`; the guard resolves the name itself and relays the bytes
  unread. An address range admits an address inside it and a name resolving
  into it, which is dialed at the address checked. Only port 22 is relayed; a refusal is journaled with
  method `SSH` and reported to the session like a web one. An ssh host gets no
  web access, and an ssh client that ignores the system config (or `-F`)
  goes nowhere.

Artifactory and the MCP upstreams need no entry: a sandbox reaches them
through registry-proxy and mcp-proxy, which hold their credentials. The
authority (`sandbox-proxy sandbox-egress-ca`, created once in
`~/.local/share/sandbox-proxy/egress-ca/`) has its key readable by the user
only and mounted into the guard containers alone.

## What it forwards

| Request | Outcome |
| --- | --- |
| any method to a `fullAccess` host (`api.anthropic.com`, `*.timeplay.me`) | the TLS connection is spliced to the site untouched, its hello replayed: no decryption, the client sees the site's own certificate |
| any method under a `pathAccess` entry (`github.com/zero4573`) | forwarded; the entry is a host and a whole path component, so `github.com/zero4573x` and another host are outside it |
| `POST .../git-upload-pack` with git's content type to a `gitFetchHosts` host | forwarded, so `git clone` and `git fetch` over HTTPS work from the forges |
| any method to an address, or a name resolving to one, inside a `fullAccess` range (`10.20.0.0/16`) | as a `fullAccess` host, rule `full-access-range`, dialed at the address checked |
| anything to a typed address outside every range | 403, rule `address`, naming `sandbox-proxy allow web add <address>` (or its /24) |
| `GET` and `HEAD` to any host name | forwarded when it has no body, is no connection upgrade, and its URL and headers are under `maxUrlBytes` (4096) and `maxHeaderBytes` (16384) |
| anything else | 403 naming `sandbox-proxy allow web add <host>`, nothing reaches the site, and the session is told (above) |

A `*.domain` entry covers every subdomain and not the domain itself. A path
that holds `;`, `\`, `..` or an encoded dot, slash, backslash, semicolon or
percent matches no `pathAccess` entry and no git fetch.

HTTPS to a host without full access is decrypted: the guard reads the server
name from the client's hello, serves a certificate for that name signed by its
own authority (`egress-guard init-ca <dir>` writes `ca.crt` and `ca.key` once),
reads the request, and makes its own verified connection to the site. The host
it sends to is the server name, whatever the inner request's `Host` says. Plain
HTTP on `:80` goes to the request's `Host`. The client side speaks HTTP/1.1
only; a client that needs HTTP/2 end to end (gRPC) or pins certificates works
only with a full-access host.

Every request is one JSON line on stdout: `action` (`allow`, `deny`,
`would-deny`, `tunnel`, `error`), `rule`, `method`, `host`, `path` (no query,
at most 200 bytes) and the `reason` of a refusal; a hello without a server
name is an `error` with rule `server-name`. `egress-guard-log` refuses
nothing: what would be refused is forwarded and logged as `would-deny`, to find
what a session needs before the rules are enforced
(`podman logs egress-guard-log | grep would-deny`).

## What it does not stop

- A `GET` still carries data out in its URL and headers, 20 kB a request at
  the default limits. The log shows it; the limits make it slow, not
  impossible.
- A full-access host is trusted whole: every method, and whatever shares its
  CDN behind the same certificate. A spliced connection goes to the name the
  hello gives, so any name under a full-access entry is reached.
- A git forge in `gitFetchHosts` receives the body of a fetch request. It is
  not readable by another account there, which is why only forges are listed.
- The guard is a lock only while `sandbox-egress` has no other route out and
  no other DNS: a sandbox given another network, or podman's DNS, would go
  around it.

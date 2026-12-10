#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
listener=""
trap '[ -z "$listener" ] || kill "$listener" 2>/dev/null; rm -rf "$tmp"' EXIT

mkdir -p "$tmp/bin" "$tmp/config/sandbox-proxy" "$tmp/run" "$tmp/state"
cat > "$tmp/bin/podman" <<'STUB'
#!/usr/bin/env bash
case "$1" in
  inspect) [ ! -f "$STUB_STATE/label" ] || echo "true $(cat "$STUB_STATE/label")" ;;
  run)
    echo run >> "$STUB_STATE/runs"
    while [ $# -gt 0 ]; do
      case "$1" in --label) echo "${2#*=}" > "$STUB_STATE/label"; shift ;; esac
      shift
    done ;;
  network) [ "$2" != inspect ] || echo 172.30.98.0/24 ;;
esac
STUB
cat > "$tmp/bin/op" <<'STUB'
#!/usr/bin/env bash
[ "$1" != item ] || echo '{"label":"password","value":"secret"}'
STUB
chmod +x "$tmp/bin/podman" "$tmp/bin/op"
echo '{"atlassian":{"url":"https://mcp.example/v1","auth":"bearer","opItem":"item"}}' > "$tmp/config/sandbox-proxy/mcp-servers.json"
echo '{}' > "$tmp/policies.json"

port="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')"

start() {
  PATH="$tmp/bin:$PATH" STUB_STATE="$tmp/state" XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" HOME="$tmp" \
    SANDBOX_PROXY_MCP_HOST_PORT="$port" MCP_GUARD=/bin/true MCP_POLICIES="$tmp/policies.json" \
    bash "$here/sandbox-proxy.sh" start mcp 2>&1
}
runs() { wc -l < "$tmp/state/runs"; }
fail() { echo "FAIL: $1" >&2; exit 1; }

out="$(start)"
[ "$(runs)" = 1 ] || fail "first start didn't create the proxy: $out"

out="$(start)"
[ "$(runs)" = 2 ] || fail "a running proxy whose host port refuses connections was kept: $out"
grep -q "127.0.0.1:$port refuses connections" <<< "$out" || fail "no reason given: $out"

python3 -c 'import socket,sys,time; s=socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1); s.bind(("127.0.0.1",int(sys.argv[1]))); s.listen(); time.sleep(60)' "$port" &
listener=$!
for _ in $(seq 50); do (exec 3<>"/dev/tcp/127.0.0.1/$port") 2>/dev/null && break; sleep 0.1; done

out="$(start)"
[ "$(runs)" = 2 ] || fail "a reachable proxy was recreated: $out"
grep -q 'MCP proxy already running for: atlassian' <<< "$out" || fail "reachable proxy not reported as running: $out"

proxy() { XDG_CONFIG_HOME="$tmp/config" HOME="$tmp" bash "$here/sandbox-proxy.sh" "$@" 2>&1; }

[ -z "$(proxy sandbox-push-owners)" ] || fail "push owners listed before any was added"
proxy push-owner add git@github.com:acme/ > /dev/null
proxy push-owner add git@ssh.bitbucket.org:team > /dev/null
proxy push-owner add git@github.com:acme > /dev/null
[ "$(proxy sandbox-push-owners)" = $'git@github.com:acme\ngit@ssh.bitbucket.org:team' ] || fail "push owners after add: $(proxy sandbox-push-owners)"
[ "$(proxy push-owner list)" = "$(proxy sandbox-push-owners)" ] || fail "push-owner list differs from sandbox-push-owners"
for bad in "" github.com:acme https://github.com/acme 'git@github.com:acme/../x' 'git@github.com:a b'; do
  if proxy push-owner add "$bad" > /dev/null; then fail "push-owner add accepted '$bad'"; fi
done
proxy push-owner remove git@github.com:acme > /dev/null
[ "$(proxy sandbox-push-owners)" = git@ssh.bitbucket.org:team ] || fail "push owners after remove: $(proxy sandbox-push-owners)"
echo '["git@ok.example:one","https://evil.example/x"]' > "$tmp/config/sandbox-proxy/push-owners.json"
[ "$(proxy sandbox-push-owners)" = git@ok.example:one ] || fail "a hand-edited bad push owner is passed on: $(proxy sandbox-push-owners)"

echo "sandbox-proxy-test: ok"

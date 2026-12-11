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
    echo "$*" > "$STUB_STATE/last-run"
    while [ $# -gt 0 ]; do
      case "$1" in
        --label) echo "${2#*=}" > "$STUB_STATE/label"; shift ;;
        --name) touch "$STUB_STATE/container.$2"; shift ;;
      esac
      shift
    done ;;
  rm) rm -f "$STUB_STATE/label" ;;
  container) [ "$2" = exists ] && [ -f "$STUB_STATE/container.$3" ] ;;
  network)
    case "$2" in
      exists) [ -f "$STUB_STATE/network.$3" ] ;;
      inspect) cat "$STUB_STATE/network.$3" ;;
      rm) rm -f "$STUB_STATE/network.${!#}" ;;
      create)
        echo "$*" >> "$STUB_STATE/networks"
        internal=false dns=true range=""
        [[ " $* " != *" --internal "* ]] || internal=true
        [[ " $* " != *" --disable-dns "* ]] || dns=false
        while [ $# -gt 1 ]; do
          [ "$1" != --subnet ] || subnet="$2"
          [ "$1" != --ip-range ] || range="$2"
          shift
        done
        echo "$subnet $internal $dns $range" > "$STUB_STATE/network.$1" ;;
    esac ;;
esac
STUB
cat > "$tmp/bin/egress-guard-stub" <<'STUB'
#!/usr/bin/env bash
[ "$1" = init-ca ] || exit 1
mkdir -p "$2"
[ -f "$2/ca.crt" ] || echo "authority $RANDOM$RANDOM" > "$2/ca.crt"
touch "$2/ca.key"
STUB
chmod +x "$tmp/bin/egress-guard-stub"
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

echo "172.30.97.0/24 true true " > "$tmp/state/network.sandbox-egress"
out="$(start)"
[ "$(cat "$tmp/state/network.sandbox-egress")" = "172.30.97.0/24 true false 172.30.97.128-172.30.97.254" ] || fail "start mcp kept an outdated sandbox-egress: $(cat "$tmp/state/network.sandbox-egress")"
[ "$(runs)" = 3 ] || fail "the MCP proxy was not recreated with sandbox-egress, which removed it: $out"

proxy() { PATH="$tmp/bin:$PATH" STUB_STATE="$tmp/state" XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" HOME="$tmp" bash "$here/sandbox-proxy.sh" "$@" 2>&1; }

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

for bad in "" '*' '*.com' 'https://example.org' 'example.org/path' 'exa mple.org' localhost '*.*.example.org' 'a..example.org'; do
  if proxy egress-allow add "$bad" > /dev/null; then fail "egress-allow add accepted '$bad'"; fi
done
[ -z "$(proxy egress-allow list)" ] || fail "egress hosts listed before any was added"
proxy egress-allow add '*.TimePlay.me' > /dev/null
proxy egress-allow add api.example.org > /dev/null
proxy egress-allow add api.example.org > /dev/null
[ "$(proxy egress-allow list)" = $'*.timeplay.me\napi.example.org' ] || fail "egress hosts after add: $(proxy egress-allow list)"
proxy egress-allow remove api.example.org > /dev/null
[ "$(proxy egress-allow list)" = '*.timeplay.me' ] || fail "egress hosts after remove: $(proxy egress-allow list)"

echo '["git@github.com:Zero4573","git@ssh.bitbucket.org:streamsix","git@git.example.net:team/repo"]' > "$tmp/config/sandbox-proxy/push-owners.json"
start_egress() {
  PATH="$tmp/bin:$PATH" STUB_STATE="$tmp/state" XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_DATA_HOME="$tmp/data" HOME="$tmp" \
    EGRESS_GUARD="$tmp/bin/egress-guard-stub" bash "$here/sandbox-proxy.sh" start egress 2>&1
}
before="$(runs)"
out="$(start_egress)" || fail "start egress failed: $out"
[ "$(runs)" = "$((before + 2))" ] || fail "start egress did not create the enforcing and the log-only guard: $out"
echo "172.30.97.0/24 true true " > "$tmp/state/network.sandbox-egress"
networks_before="$(wc -l < "$tmp/state/networks")"
rm "$tmp/run/sandbox-proxy/egress-guard.json"
start_egress > /dev/null
[ "$(wc -l < "$tmp/state/networks")" = "$((networks_before + 1))" ] || fail "a sandbox-egress network with podman's DNS was kept"
[ "$(cat "$tmp/state/network.sandbox-egress")" = "172.30.97.0/24 true false 172.30.97.128-172.30.97.254" ] || fail "sandbox-egress was recreated as: $(cat "$tmp/state/network.sandbox-egress")"
grep -q -- '--internal --disable-dns --ip-range 172.30.97.128-172.30.97.254 --subnet 172.30.97.0/24 sandbox-egress$' "$tmp/state/networks" || fail "the sandbox-egress network is not created internal, without DNS, leasing above .127: $(cat "$tmp/state/networks")"
if grep -q -- '--internal.*sandbox-egress-out' "$tmp/state/networks"; then fail "the guard's outside network is internal"; fi
guard_config="$tmp/run/sandbox-proxy/egress-guard.json"
[ "$(jq -c '.pathAccess' "$guard_config")" = '["github.com/Zero4573","bitbucket.org/streamsix","git.example.net/team/repo"]' ] || fail "pathAccess: $(jq -c '.pathAccess' "$guard_config")"
[ "$(jq -c '.gitFetchHosts' "$guard_config")" = '["bitbucket.org","git.example.net","github.com","gitlab.com"]' ] || fail "gitFetchHosts: $(jq -c '.gitFetchHosts' "$guard_config")"
jq -e '.fullAccess | index("*.timeplay.me") and index("api.anthropic.com")' "$guard_config" > /dev/null || fail "fullAccess: $(jq -c '.fullAccess' "$guard_config")"
jq -e '.quietHosts | index("http-intake.logs.us5.datadoghq.com") and index("mcp-proxy.anthropic.com")' "$guard_config" > /dev/null || fail "quietHosts: $(jq -c '.quietHosts' "$guard_config")"
[ "$(jq -c '[.address, .logOnly]' "$guard_config")" = '["172.30.97.2",false]' ] || fail "the enforcing guard: $(jq -c . "$guard_config")"
[ "$(jq -c '.localNames' "$guard_config")" = '{"registry-proxy":"172.30.97.3","registry-cache":"172.30.97.6","mcp-proxy":"172.30.97.4"}' ] || fail "localNames: $(jq -c '.localNames' "$guard_config")"
log_guard_config="$tmp/run/sandbox-proxy/egress-guard-log.json"
[ "$(jq -c '[.address, .logOnly]' "$log_guard_config")" = '["172.30.97.5",true]' ] || fail "the log-only guard: $(jq -c . "$log_guard_config")"
[ "$(jq -c 'del(.address, .logOnly)' "$log_guard_config")" = "$(jq -c 'del(.address, .logOnly)' "$guard_config")" ] || fail "the two guards' rules differ"
guarded() {
  PATH="$tmp/bin:$PATH" STUB_STATE="$tmp/state" XDG_RUNTIME_DIR="$tmp/run" XDG_CONFIG_HOME="$tmp/config" XDG_DATA_HOME="$tmp/data" HOME="$tmp" \
    EGRESS_GUARD="$tmp/bin/egress-guard-stub" bash "$here/sandbox-proxy.sh" "$@" 2>&1
}
before="$(runs)"
out="$(guarded egress-allow add late.example.org)" || fail "egress-allow add with a running guard failed: $out"
[ "$(runs)" = "$((before + 2))" ] || fail "egress-allow add did not restart the running guard: $out"
jq -e '.fullAccess | index("late.example.org")' "$guard_config" > /dev/null || fail "the restarted guard lacks the added host: $(jq -c '.fullAccess' "$guard_config")"
guarded egress-allow add late.example.org > /dev/null
[ "$(runs)" = "$((before + 2))" ] || fail "an unchanged egress list restarted the guard"
guarded egress-allow remove late.example.org > /dev/null
[ "$(runs)" = "$((before + 4))" ] || fail "egress-allow remove did not restart the running guard"
if jq -e '.fullAccess | index("late.example.org")' "$guard_config" > /dev/null; then fail "the removed host is still in the guard's config"; fi
guarded push-owner add git@gitlab.com:late-owner > /dev/null
[ "$(runs)" = "$((before + 6))" ] || fail "push-owner add did not restart the running guard"
jq -e '.pathAccess | index("gitlab.com/late-owner")' "$guard_config" > /dev/null || fail "the restarted guard lacks the new push owner: $(jq -c '.pathAccess' "$guard_config")"
guarded push-owner remove git@gitlab.com:late-owner > /dev/null
[ "$(runs)" = "$((before + 8))" ] || fail "push-owner remove did not restart the running guard"

guarded port-relay claude-sandbox-app-ports 172.30.97.130 127.0.0.1:8080 10.0.0.5:3000 > /dev/null || fail "port-relay failed"
relay_run="$(cat "$tmp/state/last-run")"
[[ "$relay_run" == *"--name claude-sandbox-app-ports "* && "$relay_run" == *" -p 127.0.0.1:8080:8080 -p 10.0.0.5:3000:3000 "* ]] || fail "port-relay publishes: $relay_run"
[[ "$relay_run" == *"--network sandbox-egress-out --network sandbox-egress "* ]] || fail "port-relay networks: $relay_run"
[[ "$relay_run" == *" relay 172.30.97.130 8080 3000" ]] || fail "port-relay command: $relay_run"
for bad in 8080 0.0.0.0 '127.0.0.1:http' ':8080'; do
  if guarded port-relay relay-name 172.30.97.130 "$bad" > /dev/null; then fail "port-relay accepted '$bad'"; fi
done
for bad in 'bad name' claude-sandbox-app; do
  if guarded port-relay relay-name "$bad" 127.0.0.1:8080 > /dev/null; then fail "port-relay accepted the target '$bad', not an address"; fi
done

ca="$(XDG_DATA_HOME="$tmp/data" EGRESS_GUARD="$tmp/bin/egress-guard-stub" proxy sandbox-egress-ca)"
[ -s "$ca" ] && [ "$ca" = "$tmp/data/sandbox-proxy/egress-ca/ca.crt" ] || fail "sandbox-egress-ca printed '$ca'"
[ "$(proxy sandbox-egress-guard)" = 172.30.97.2 ] || fail "sandbox-egress-guard: $(proxy sandbox-egress-guard)"
[ "$(proxy sandbox-egress-guard log)" = 172.30.97.5 ] || fail "sandbox-egress-guard log: $(proxy sandbox-egress-guard log)"

echo "sandbox-proxy-test: ok"

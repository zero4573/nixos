#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
pids=()
trap 'kill "${pids[@]}" 2>/dev/null || true; rm -rf "$tmp"' EXIT
fail() { echo "FAIL: $1" >&2; exit 1; }

free_port() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])'; }
wait_for_port() { for _ in $(seq 100); do (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && return 0; sleep 0.1; done; fail "nothing listens on $1"; }

cat > "$tmp/upstream.py" <<'PY'
import sys
from http.server import BaseHTTPRequestHandler, HTTPServer

name, port, status, log = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4]

class Handler(BaseHTTPRequestHandler):
    def answer(self):
        with open(log, "a") as seen:
            seen.write(f"{name} {self.command} {self.path} auth={self.headers.get('Authorization', '-')}\n")
        self.send_response(status)
        self.send_header("Content-Length", "0")
        self.end_headers()
    do_GET = do_HEAD = do_PUT = do_POST = do_DELETE = do_PATCH = answer
    def log_message(self, *args):
        pass

HTTPServer(("127.0.0.1", port), Handler).serve_forever()
PY

artifactory_port="$(free_port)"
cache_port="$(free_port)"
npm_port="$(free_port)"
vhost_port="$(free_port)"
log="$tmp/seen.log"
: > "$log"
python3 "$tmp/upstream.py" artifactory "$artifactory_port" 200 "$log" & pids+=($!)
python3 "$tmp/upstream.py" cache "$cache_port" 404 "$log" & pids+=($!)
python3 "$tmp/upstream.py" npm "$npm_port" 200 "$log" & pids+=($!)

{
  printf '{\n\tadmin off\n\tskip_install_trust\n}\n'
  sed -e "s|reverse_proxy https://{\$ARTIFACTORY_HOST}|reverse_proxy http://127.0.0.1:$artifactory_port|" \
      -e "s|registry-cache:5000|127.0.0.1:$cache_port|" \
      -e "s|npm-proxy:4873|127.0.0.1:$npm_port|" "$here/registry-caddyfile"
} > "$tmp/Caddyfile"
grep -q "127.0.0.1:$artifactory_port" "$tmp/Caddyfile" || fail "the test did not point the Artifactory upstream at its stub"

XDG_DATA_HOME="$tmp/data" XDG_CONFIG_HOME="$tmp/config" HOME="$tmp" \
  ARTIFACTORY_HOST="localhost:$vhost_port" ARTIFACTORY_BASIC_AUTH=c2VjcmV0 \
  NPM_STRIP_PREFIX=/artifactory/api/npm/npm-virtual GO_PATH_PREFIX=/artifactory/api/go/go-virtual \
  caddy run --config "$tmp/Caddyfile" --adapter caddyfile > "$tmp/caddy.log" 2>&1 & pids+=($!)
wait_for_port 7080 || { cat "$tmp/caddy.log" >&2; exit 1; }
wait_for_port "$vhost_port"

status() { curl -s -k -o /dev/null -w '%{http_code}' --path-as-is "$@"; }
forwarded() { grep -c "^artifactory $1 " "$log" || true; }

expect_forwarded() {
  local method="$1" url="$2" before code
  before="$(forwarded "$method")"
  code="$(status -X "$method" "$url")"
  [ "$code" = 200 ] || fail "$method $url answered $code, want 200"
  [ "$(forwarded "$method")" = "$((before + 1))" ] || fail "$method $url did not reach Artifactory"
}
expect_refused() {
  local method="$1" url="$2" before code
  before="$(wc -l < "$log")"
  code="$(status -X "$method" "$url")"
  [ "$code" = 403 ] || fail "$method $url answered $code, want 403"
  [ "$(wc -l < "$log")" = "$before" ] || fail "$method $url reached an upstream: $(tail -1 "$log")"
}

plain="http://127.0.0.1:7080"
expect_forwarded GET "$plain/artifactory/java-virtual/org/acme/lib/1.0/lib-1.0.pom"
expect_forwarded HEAD "$plain/artifactory/libs-release-local/org/acme/lib/1.0/lib-1.0.jar"
expect_forwarded GET "$plain/artifactory/api/go/go-virtual/github.com/acme/lib/@v/list"
grep -q '^artifactory GET /artifactory/api/go/go-virtual/.* auth=Basic c2VjcmV0$' "$log" || fail "a forwarded read carries no credential"

for method in PUT POST DELETE PATCH; do
  expect_refused "$method" "$plain/artifactory/java-virtual/org/acme/lib/1.0/lib-1.0.jar"
  expect_refused "$method" "$plain/artifactory/api/go/go-virtual/github.com/acme/lib/@v/list"
done
for path in \
  /artifactory/api/security/encryptedPassword \
  /artifactory/API/security/encryptedPassword \
  /artifactory//api/security/encryptedPassword \
  /artifactory/%61pi/security/encryptedPassword \
  '/artifactory/api;x/security/encryptedPassword' \
  '/artifactory;x/api/security/encryptedPassword' \
  /artifactory/java-virtual/../api/security/encryptedPassword \
  /artifactory/java-virtual/%2e%2e/api/security/encryptedPassword \
  /artifactory/java-virtual/..%2fapi/security/encryptedPassword \
  '/artifactory/java-virtual/..%5Capi/security/encryptedPassword' \
  /artifactory/api/go/go-virtual/../../security/encryptedPassword \
  /artifactory/api/go/other-repo/github.com/acme/lib/@v/list \
  /artifactory/api/repositories \
  /artifactory/api/npm/npm-virtual/left-pad \
  /access/api/v1/tokens \
  /ui/api/v1/ui/auth/current \
  /; do
  expect_refused GET "$plain$path"
done

vhost="https://localhost:$vhost_port"
expect_forwarded GET "$vhost/v2/docker-virtual/alpine/manifests/3"
expect_forwarded HEAD "$vhost/v2/docker-virtual/alpine/blobs/sha256:abc"
for method in PUT POST DELETE PATCH; do
  expect_refused "$method" "$vhost/v2/docker-virtual/alpine/blobs/uploads/"
done
[ "$(status "$vhost/artifactory/api/npm/npm-virtual/left-pad")" = 200 ] || fail "an npm read did not reach the npm cache"
grep -q '^npm GET /left-pad auth=-$' "$log" || fail "the npm cache got: $(grep '^npm ' "$log" | tail -1)"
if grep -q '^artifactory .* /artifactory/api/npm' "$log"; then fail "an npm request reached Artifactory with the credential"; fi

echo "registry-caddyfile-test: ok"

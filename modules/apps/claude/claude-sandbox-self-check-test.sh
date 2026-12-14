#!/usr/bin/env bash
set -euo pipefail

script="$(realpath "${1:-$(dirname "${BASH_SOURCE[0]}")/claude-sandbox-self-check.sh}")"
root="$(realpath "$(mktemp -d)")"
trap 'rm -rf "$root"' EXIT

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
pass() { echo "ok: $*"; }

unset SANDBOX_EGRESS_GUARD
stubs="$root/stubs"
mkdir -p "$stubs"
for t in git jj ssh-keygen kill pkill killall rg nix; do
  printf '#!%s\nexit 0\n' "$BASH" > "$stubs/$t"
  chmod +x "$stubs/$t"
done
SELF_CHECK_JQ="$(command -v jq)"
export SELF_CHECK_JQ
export SELF_CHECK_TOOLS="git jj ssh-keygen kill pkill killall rg jq nix"
export SELF_CHECK_RULES='["Bash(kill:*)","Bash(pkill:*)","Bash(killall:*)"]'
export SELF_CHECK_CONTAINER_MARKER="$root/containerenv"
export SELF_CHECK_SETTINGS="$root/managed-settings.json"
touch "$SELF_CHECK_CONTAINER_MARKER"
good='{"permissions":{"allow":["Bash(killall:*)","Bash(kill:*)","Bash(pkill:*)"]}}'
echo "$good" > "$SELF_CHECK_SETTINGS"
docker_socket="$root/podman.sock"
ssh-agent -a "$docker_socket" > "$root/agent.env"
trap 'kill "$(sed -n "s/^SSH_AGENT_PID=\([0-9]*\);.*/\1/p" "$root/agent.env")"; rm -rf "$root"' EXIT
export DOCKER_HOST="unix://$docker_socket"

run() {
  local name="$1" want="$2" re="$3" out rc=0
  out="$(PATH="${TEST_PATH:-$stubs:$PATH}" "$BASH" "$script" 2>&1)" || rc=$?
  last_out="$out"
  if [[ "$rc" != "$want" ]]; then fail "$name: exit $rc, want $want: $out"
  elif ! grep -Eq "$re" <<< "$out"; then fail "$name: no match for /$re/: $out"
  else pass "$name"; fi
}

run "all present" 0 '^ok: managed settings'
if grep -Eq '^missing:' <<< "$last_out"; then
  fail "all present: unexpected missing line"
fi

run "docker api socket live" 0 "^ok: DOCKER_HOST socket at $docker_socket"
DOCKER_HOST="unix://$root/no-such.sock" run "docker api socket absent" 1 '^missing: DOCKER_HOST .*no-such.sock is not a socket'
DOCKER_HOST="" run "docker api host unset" 1 '^missing: DOCKER_HOST is not set'

{
  printf '#!%s\n' "$BASH"
  cat <<'STUB'
echo "default via ${STUB_ROUTE_VIA:-172.30.97.2} dev eth0"
STUB
} > "$stubs/ip"
chmod +x "$stubs/ip"
SANDBOX_EGRESS_GUARD=http://172.30.97.2 run "guarded route" 0 '^ok: addresses outside the sandbox route through the guard 172.30.97.2'
SANDBOX_EGRESS_GUARD=http://172.30.97.2 STUB_ROUTE_VIA=10.0.2.2 run "unguarded route" 1 '^missing: the default route is not via the guard 172.30.97.2'

export SELF_CHECK_TOOLS="$SELF_CHECK_TOOLS no-such-tool-xyz"
run "missing tool" 1 '^missing: no-such-tool-xyz'
export SELF_CHECK_TOOLS="git jj ssh-keygen kill pkill killall rg jq nix"

echo '{"permissions":{"allow":["Bash(kill:*)"]}}' > "$SELF_CHECK_SETTINGS"
run "too few rules" 1 '^missing: managed settings permissions.allow'
echo '{"permissions":{"allow":["Bash(kill:*)","Bash(pkill:*)","Bash(killall:*)","Bash(rm:*)"]}}' > "$SELF_CHECK_SETTINGS"
run "extra rule" 1 '^missing: managed settings permissions.allow'
echo '{}' > "$SELF_CHECK_SETTINGS"
run "no rules" 1 '^missing: managed settings permissions.allow'
rm "$SELF_CHECK_SETTINGS"
run "absent settings" 1 '^missing: .* not readable'
echo "$good" > "$SELF_CHECK_SETTINGS"

mkdir "$root/nojq"
cp "$stubs"/* "$root/nojq/"
TEST_PATH="$root/nojq" run "no jq on PATH" 1 '^missing: jq not on PATH'
mkdir "$root/nokill"
cp "$stubs"/* "$root/nokill/"
rm "$root/nokill/kill"
TEST_PATH="$root/nokill" run "builtin kill only" 1 '^missing: kill not on PATH'

saved_tools="$SELF_CHECK_TOOLS"
unset SELF_CHECK_TOOLS
run "tools unset" 3 'usage error'
export SELF_CHECK_TOOLS="$saved_tools"
unset SELF_CHECK_RULES
run "rules unset" 3 'usage error'
export SELF_CHECK_RULES='["Bash(kill:*)","Bash(pkill:*)","Bash(killall:*)"]'

rm "$SELF_CHECK_CONTAINER_MARKER"
run "not in a container" 2 'not in the sandbox container'

if ((failures)); then echo "$failures failure(s)" >&2; exit 1; fi
echo "all passed"

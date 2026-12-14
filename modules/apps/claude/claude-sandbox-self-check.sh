#!/usr/bin/env bash
set -euo pipefail

marker="${SELF_CHECK_CONTAINER_MARKER:-/run/.containerenv}"
settings="${SELF_CHECK_SETTINGS:-/etc/claude-code/managed-settings.json}"
jq="${SELF_CHECK_JQ:-jq}"
timeout_cmd="${SELF_CHECK_TIMEOUT:-timeout}"

if [[ -z "${SELF_CHECK_TOOLS:-}" || -z "${SELF_CHECK_RULES:-}" ]]; then
  echo "usage error: SELF_CHECK_TOOLS and SELF_CHECK_RULES must be set" >&2
  exit 3
fi
tools="$SELF_CHECK_TOOLS"
rules="$SELF_CHECK_RULES"

if [[ ! -e "$marker" ]]; then
  echo "not in the sandbox container ($marker is absent): nothing to check"
  exit 2
fi
echo "ok: running in a container"

missing=0

for tool in $tools; do
  if path="$(type -P "$tool")"; then
    echo "ok: $tool on PATH ($path)"
  else
    echo "missing: $tool not on PATH"
    missing=1
  fi
done

# shellcheck disable=SC2016 # the jq program is not shell
if [[ ! -r "$settings" ]]; then
  echo "missing: $settings not readable"
  missing=1
elif ! actual="$("$jq" -c '.permissions.allow' "$settings" 2>/dev/null)"; then
  echo "missing: $settings is not valid JSON"
  missing=1
elif "$jq" -n -e --argjson a "$actual" --argjson e "$rules" \
  '($a | type) == "array" and ($a | sort) == ($e | sort)' > /dev/null; then
  echo "ok: managed settings permissions.allow is exactly $rules"
else
  echo "missing: managed settings permissions.allow is $actual, expected $rules"
  missing=1
fi

docker_socket="${DOCKER_HOST#unix://}"
if [[ -z "${DOCKER_HOST:-}" ]]; then
  echo "missing: DOCKER_HOST is not set"
  missing=1
elif [[ -S "$docker_socket" ]]; then
  echo "ok: DOCKER_HOST socket at $docker_socket"
else
  echo "missing: DOCKER_HOST $DOCKER_HOST is not a socket"
  missing=1
fi

if [[ -n "${SANDBOX_EGRESS_GUARD:-}" ]]; then
  guard_ip="${SANDBOX_EGRESS_GUARD#http://}"
  if [[ " $(ip route show default 2>/dev/null) " == *" via $guard_ip "* ]]; then
    echo "ok: addresses outside the sandbox route through the guard $guard_ip"
  else
    echo "missing: the default route is not via the guard $guard_ip, so a bare address can't reach it"
    missing=1
  fi
fi

if command -v nix > /dev/null &&
  "$timeout_cmd" 10 nix store info > /dev/null 2>&1; then
  echo "info: nix store answering"
else
  echo "info: nix store not answering"
fi

exit "$missing"

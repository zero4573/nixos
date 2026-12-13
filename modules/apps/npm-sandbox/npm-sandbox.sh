port_flags=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --ports)
      if [[ $# -lt 2 ]]; then
        echo "npm-sandbox: --ports requires a value" >&2
        exit 1
      fi
      IFS=',' read -ra ports <<< "$2"
      for p in "${ports[@]}"; do
        if ! [[ "$p" =~ ^[0-9]+$ ]]; then
          echo "npm-sandbox: --ports value must be a comma-separated list of numbers: $p" >&2
          exit 1
        fi
        port_flags+=(-p "$p:$p")
      done
      shift 2
      ;;
    *)
      break
      ;;
  esac
done

project_root="$PWD"

if ! current_line="$(asdf current nodejs --no-header 2>&1)"; then
  echo "npm-sandbox: could not resolve a nodejs version via asdf for $project_root" >&2
  echo "$current_line" >&2
  exit 1
fi
node_version="$(awk '{print $2}' <<< "$current_line")"

mounts=(-v "$project_root:$project_root:rw")
network_flags=()
tmp_dir=""
if command -v sandbox-proxy >/dev/null 2>&1 && sandbox-proxy sandbox-configured; then
  sandbox-proxy start registry

  tmp_dir="$(mktemp -d)"
  trap 'rm -rf "$tmp_dir"' EXIT
  sandbox-proxy sandbox-npmrc > "$tmp_dir/.npmrc"

  network_flags+=(--network sandbox-registry)
  mounts+=(-v "$tmp_dir/.npmrc:$HOME/.npmrc:ro")

  if extra_host="$(sandbox-proxy sandbox-extra-host 2>/dev/null)"; then
    network_flags+=(--add-host "$extra_host")
  fi
fi

systemd-run --user --scope --quiet --collect --slice=aisandbox.slice -- \
podman run --rm -it \
  --pull=missing \
  "${port_flags[@]}" \
  "${network_flags[@]}" \
  "${mounts[@]}" \
  -w "$project_root" \
  -e HOME="$HOME" \
  "docker.io/library/node:$node_version" \
  npm "$@"
code=$?
exit "$code"

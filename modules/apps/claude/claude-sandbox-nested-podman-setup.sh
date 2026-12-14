set -e
mkdir -p /etc/containers /var/lib/containers/storage /run/containers/storage
echo "root:1:65535" > /etc/subuid
echo "root:1:65535" > /etc/subgid

cat > /etc/containers/storage.conf <<EOF
[storage]
driver = "overlay"
runroot = "/run/containers/storage"
graphroot = "/var/lib/containers/storage"
EOF

cat > /etc/containers/registries.conf <<EOF
unqualified-search-registries = ["docker.io"]
EOF

if [ -n "${REGISTRY_MIRROR_PREFIX:-}" ]; then
  mirror_location="registry-cache:5000"
  if [ "$REGISTRY_MIRROR_PREFIX" != "${REGISTRY_MIRROR_PREFIX#*/}" ]; then
    mirror_location="registry-cache:5000/${REGISTRY_MIRROR_PREFIX#*/}"
  fi

  cat >> /etc/containers/registries.conf <<EOF

[[registry]]
prefix = "$REGISTRY_MIRROR_PREFIX"
location = "$REGISTRY_MIRROR_PREFIX"
insecure = true

[[registry.mirror]]
location = "$mirror_location"
insecure = true

# redirect docker.io requests to proxy mirror
[[registry]]
prefix = "docker.io"
location = "docker.io"

[[registry.mirror]]
location = "$mirror_location"
insecure = true
EOF
fi

cat > /etc/containers/policy.json <<'INNEREOF'
{ "default": [{ "type": "insecureAcceptAnything" }] }
INNEREOF

conmon_path="$(command -v conmon)"
crun_path="$(command -v crun)"

cat > /etc/containers/containers.conf <<EOF
[engine]
conmon_path = ["$conmon_path"]
runtime = "crun"
[engine.runtimes]
crun = ["$crun_path"]
[network]
network_backend = "netavark"
EOF

inner_container_settings=()
if [ -n "${REGISTRY_MIRROR_PREFIX:-}" ]; then
  inner_container_settings+=('netns = "host"')
fi
if [ -n "${SANDBOX_EGRESS_GUARD:-}" ]; then
  inner_bundle=/run/sandbox-egress/ca-bundle.crt
  inner_container_settings+=("volumes = [\"$SSL_CERT_FILE:$inner_bundle:ro\"]")
  inner_bundle_env=()
  for ca_var in SSL_CERT_FILE NODE_EXTRA_CA_CERTS CURL_CA_BUNDLE GIT_SSL_CAINFO REQUESTS_CA_BUNDLE PIP_CERT; do
    inner_bundle_env+=("\"$ca_var=$inner_bundle\"")
  done
  inner_container_settings+=("env = [$(IFS=,; echo "${inner_bundle_env[*]}")]")
fi
if [ ${#inner_container_settings[@]} -gt 0 ]; then
  printf '[containers]\n%s\n' "$(printf '%s\n' "${inner_container_settings[@]}")" >> /etc/containers/containers.conf
fi

export XDG_RUNTIME_DIR=/run/user/0
mkdir -p "$XDG_RUNTIME_DIR"

if [ -n "${SANDBOX_EGRESS_GUARD:-}" ]; then
  ip route replace default via "${SANDBOX_EGRESS_GUARD#http://}" ||
    echo "claude-sandbox: no route through the egress guard; bare addresses stay unreachable" >&2
fi

docker_api_socket=/run/podman/podman.sock
mkdir -p "${docker_api_socket%/*}"
podman system service --time=0 "unix://$docker_api_socket" > /var/log/podman-docker-api.log 2>&1 &
export DOCKER_HOST="unix://$docker_api_socket"

exec "$@"

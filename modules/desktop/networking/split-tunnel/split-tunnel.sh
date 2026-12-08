set -euo pipefail

config_dir="${SPLIT_TUNNEL_CONFIG_DIR:-/etc/split-tunnel}"
run_dir="${SPLIT_TUNNEL_RUN_DIR:-/run/split-tunnel}"
delegate_dir="${SPLIT_TUNNEL_DELEGATE_DIR:-/run/systemd/dns-delegate.d}"
listen_address="127.0.0.2"
nft_table="split_tunnel"
rule_priority=5000
first_mark=672
first_route_table=866
max_tunnels=16

die() { echo "split-tunnel: $*" >&2; exit 1; }

usage() {
  cat <<USAGE
usage:
  split-tunnel add <name> --connection <NetworkManager connection> --dns <IPv4> <domain>...
  split-tunnel rm <name>
  split-tunnel ls
  split-tunnel apply
  split-tunnel dispatch <interface> <action>

add, rm and apply need root. A tunnel starts carrying its domains the next time its
connection comes up.
USAGE
}

tunnel_file() { echo "$config_dir/$1.conf"; }
active_file() { echo "$run_dir/active/$1"; }
delegate_file() { echo "$delegate_dir/split-tunnel-$1.dns-delegate"; }

tunnel_names() {
  local f
  for f in "$config_dir"/*.conf; do
    [ -e "$f" ] || continue
    basename "$f" .conf
  done
}

tunnel_field() {
  local key value
  while IFS='=' read -r key value; do
    if [ "$key" = "$2" ]; then echo "$value"; fi
  done < "$(tunnel_file "$1")"
}

tunnel_mark() { echo $((first_mark + $(tunnel_field "$1" slot))); }
tunnel_route_table() { echo $((first_route_table + $(tunnel_field "$1" slot))); }
tunnel_set() { echo "slot$(tunnel_field "$1" slot)"; }

tunnel_of_connection() {
  local name
  for name in $(tunnel_names); do
    if [ "$(tunnel_field "$name" connection)" = "$1" ]; then
      echo "$name"
      return
    fi
  done
}

free_slot() {
  local slot name taken
  for ((slot = 0; slot < max_tunnels; slot++)); do
    taken=0
    for name in $(tunnel_names); do
      if [ "$(tunnel_field "$name" slot)" = "$slot" ]; then taken=1; fi
    done
    if [ "$taken" = 0 ]; then
      echo "$slot"
      return
    fi
  done
  die "at most $max_tunnels tunnels"
}

valid_name() { [[ "$1" =~ ^[a-z0-9][a-z0-9-]{0,30}$ ]]; }
valid_ipv4() { [[ "$1" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]]; }
valid_domain() { [[ "$1" =~ ^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,}$ ]]; }

write_dnsmasq_config() {
  local name domain
  {
    echo "listen-address=$listen_address"
    echo "bind-interfaces"
    echo "no-resolv"
    echo "no-hosts"
    echo "filter-AAAA"
    for name in $(tunnel_names); do
      for domain in $(tunnel_field "$name" domain); do
        echo "server=/$domain/$(tunnel_field "$name" dns)"
        echo "nftset=/$domain/4#inet#$nft_table#$(tunnel_set "$name")"
      done
    done
  } > "$run_dir/dnsmasq.conf"
}

write_nft_ruleset() {
  local name
  {
    echo "table inet $nft_table"
    echo "delete table inet $nft_table"
    echo "table inet $nft_table {"
    for name in $(tunnel_names); do
      echo "  set $(tunnel_set "$name") { type ipv4_addr; }"
    done
    echo "  chain mark_output {"
    echo "    type route hook output priority mangle;"
    for name in $(tunnel_names); do
      echo "    ip daddr @$(tunnel_set "$name") meta mark set $(tunnel_mark "$name")"
    done
    echo "  }"
    echo "  chain masquerade_marked {"
    echo "    type nat hook postrouting priority srcnat;"
    for name in $(tunnel_names); do
      echo "    meta mark $(tunnel_mark "$name") masquerade"
    done
    echo "  }"
    echo "}"
  } > "$run_dir/ruleset.nft"
}

sync_policy_rules() {
  local name
  while ip -4 rule del priority "$rule_priority" 2>/dev/null; do :; done
  for name in $(tunnel_names); do
    ip -4 rule add priority "$rule_priority" fwmark "$(tunnel_mark "$name")" lookup "$(tunnel_route_table "$name")"
  done
}

reload_resolver() {
  systemctl reload systemd-resolved.service
  resolvectl flush-caches
}

apply() {
  mkdir -p "$config_dir" "$run_dir/active" "$delegate_dir"
  write_dnsmasq_config
  write_nft_ruleset
  nft -f "$run_dir/ruleset.nft"
  sync_policy_rules
  if [ -n "$(tunnel_names)" ]; then
    systemctl restart split-tunnel-dnsmasq.service
  else
    systemctl stop split-tunnel-dnsmasq.service
  fi
  resolvectl flush-caches
}

add() {
  local name="${1:-}" connection="" dns="" slot domain
  local -a domains=()
  [ -n "$name" ] || { usage >&2; exit 2; }
  shift
  while [ $# -gt 0 ]; do
    case "$1" in
      --connection) connection="${2:-}"; shift 2 ;;
      --dns) dns="${2:-}"; shift 2 ;;
      -*) die "unknown option $1" ;;
      *) domains+=("${1,,}"); shift ;;
    esac
  done
  valid_name "$name" || die "'$name' is no tunnel name: lower-case letters, digits and dashes"
  [ -n "$connection" ] || die "--connection names the NetworkManager connection (nmcli connection show)"
  [[ "$connection" != *$'\n'* ]] || die "the connection name holds a line break"
  valid_ipv4 "$dns" || die "--dns takes the IPv4 address of the DNS server behind the tunnel"
  [ "${#domains[@]}" -gt 0 ] || die "name at least one domain"
  for domain in "${domains[@]}"; do
    valid_domain "$domain" || die "'$domain' is no domain name"
  done
  mkdir -p "$config_dir"
  if [ -e "$(tunnel_file "$name")" ]; then
    slot="$(tunnel_field "$name" slot)"
  else
    slot="$(free_slot)"
  fi
  {
    echo "connection=$connection"
    echo "dns=$dns"
    echo "slot=$slot"
    for domain in "${domains[@]}"; do echo "domain=$domain"; done
  } > "$(tunnel_file "$name").new"
  mv "$(tunnel_file "$name").new" "$(tunnel_file "$name")"
  apply
  if [ -e "$(active_file "$name")" ]; then
    write_delegate "$name"
    reload_resolver
  else
    echo "$name: reconnect '$connection' to start tunnelling ${domains[*]}"
  fi
}

remove() {
  local name="${1:-}"
  [ -n "$name" ] && [ -e "$(tunnel_file "$name")" ] || die "no tunnel '$name' (split-tunnel ls)"
  ip -4 route flush table "$(tunnel_route_table "$name")" 2>/dev/null || true
  rm -f "$(tunnel_file "$name")" "$(active_file "$name")" "$(delegate_file "$name")"
  apply
  reload_resolver
}

list() {
  local name state
  for name in $(tunnel_names); do
    state="down"
    if [ -e "$(active_file "$name")" ]; then state="up on $(cat "$(active_file "$name")")"; fi
    echo "$name · $(tunnel_field "$name" connection) · $state · dns $(tunnel_field "$name" dns) · mark $(tunnel_mark "$name") · table $(tunnel_route_table "$name") · $(tunnel_field "$name" domain | tr '\n' ' ')"
  done
}

write_delegate() {
  local domain
  {
    echo "[Delegate]"
    echo "DNS=$listen_address"
    printf 'Domains='
    for domain in $(tunnel_field "$1" domain); do printf '~%s ' "$domain"; done
    echo
  } > "$(delegate_file "$1")"
}

connection_up() {
  local name="$1" interface="$2"
  mkdir -p "$run_dir/active" "$delegate_dir"
  ip -4 route replace default dev "$interface" table "$(tunnel_route_table "$name")"
  echo "$interface" > "$(active_file "$name")"
  resolvectl domain "$interface" ""
  write_delegate "$name"
  reload_resolver
}

connection_down() {
  rm -f "$(active_file "$1")" "$(delegate_file "$1")"
  reload_resolver
}

drop_link_domains_of_active_tunnels() {
  local name interface
  for name in $(tunnel_names); do
    [ -e "$(active_file "$name")" ] || continue
    interface="$(cat "$(active_file "$name")")"
    ip link show dev "$interface" > /dev/null 2>&1 || continue
    resolvectl domain "$interface" "" || true
  done
}

dispatch() {
  local interface="${1:-}" action="${2:-}" name
  case "$action" in
    vpn-up | up)
      name="$(tunnel_of_connection "${CONNECTION_ID:-}")"
      [ -n "$name" ] || return 0
      connection_up "$name" "${VPN_IP_IFACE:-${DEVICE_IP_IFACE:-$interface}}"
      ;;
    vpn-down | down)
      name="$(tunnel_of_connection "${CONNECTION_ID:-}")"
      [ -n "$name" ] || return 0
      connection_down "$name"
      ;;
    dns-change)
      drop_link_domains_of_active_tunnels
      ;;
  esac
}

case "${1:-}" in
  add) shift; add "$@" ;;
  rm) shift; remove "$@" ;;
  ls) list ;;
  apply) apply ;;
  dispatch) shift; dispatch "$@" ;;
  -h | --help | help) usage ;;
  *) usage >&2; exit 2 ;;
esac

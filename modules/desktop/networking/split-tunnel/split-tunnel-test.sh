#!/usr/bin/env bash
# shellcheck disable=SC2015  # `A && ok || fail`: ok never fails
set -euo pipefail

script="$(realpath "${1:-$(dirname "${BASH_SOURCE[0]}")/split-tunnel.sh}")"
root="$(realpath "$(mktemp -d)")"
trap 'rm -rf "$root"' EXIT

failures=0
fail() { echo "FAIL: $*" >&2; failures=$((failures + 1)); }
ok() { echo "ok: $*"; }

stubs="$root/stubs"
calls="$root/calls"
mkdir -p "$stubs"
for tool in nft resolvectl systemctl; do
  { printf '#!%s\n' "$BASH"; printf 'echo "%s $*" >> %q\n' "$tool" "$calls"; } > "$stubs/$tool"
  chmod +x "$stubs/$tool"
done
{ printf '#!%s\n' "$BASH"; printf 'calls=%q\n' "$calls"; cat; } > "$stubs/ip" <<'STUB'
echo "ip $*" >> "$calls"
if [ "$2 $3" = "rule del" ]; then exit 2; fi
if [ "$1 $2" = "link show" ] && [ "$4" = "${STUB_GONE_INTERFACE:-}" ]; then exit 1; fi
STUB
chmod +x "$stubs/ip"

export SPLIT_TUNNEL_CONFIG_DIR="$root/etc"
export SPLIT_TUNNEL_RUN_DIR="$root/run"
export SPLIT_TUNNEL_DELEGATE_DIR="$root/delegates"
real_path="$PATH"
export PATH="$stubs:$PATH"

run() { bash "$script" "$@"; }
called() { grep -qxF -- "$1" "$calls"; }
expect_call() { called "$1" && ok "$2" || fail "$2: no call '$1'"; }
expect_line() { grep -qxF -- "$2" "$1" && ok "$3" || fail "$3: no line '$2' in $1"; }

run add office --connection "Office VPN" --dns 10.20.98.97 Example.com example.org > "$root/out"
expect_line "$root/etc/office.conf" "connection=Office VPN" "add records the connection"
expect_line "$root/etc/office.conf" "slot=0" "the first tunnel takes slot 0"
expect_line "$root/etc/office.conf" "domain=example.com" "domains are lower-cased"
expect_line "$root/run/dnsmasq.conf" "server=/example.org/10.20.98.97" "dnsmasq asks the tunnel's DNS for the domain"
expect_line "$root/run/dnsmasq.conf" "nftset=/example.org/4#inet#split_tunnel#slot0" "dnsmasq fills the tunnel's set"
expect_line "$root/run/dnsmasq.conf" "listen-address=127.0.0.2" "dnsmasq listens on its own loopback address"
expect_line "$root/run/ruleset.nft" "    ip daddr @slot0 meta mark set 672" "answers in the set are marked"
expect_line "$root/run/ruleset.nft" "    meta mark 672 masquerade" "marked packets are masqueraded"
expect_call "ip -4 rule add priority 5000 fwmark 672 lookup 866" "marked packets look up the tunnel's table"
expect_call "systemctl restart split-tunnel-dnsmasq.service" "dnsmasq restarts on the new config"
expect_call "resolvectl flush-caches" "cached answers are dropped so the next lookup fills the set"
grep -q "reconnect 'Office VPN'" "$root/out" && ok "add says to reconnect" || fail "add says to reconnect"
[ ! -e "$root/delegates/split-tunnel-office.dns-delegate" ] && ok "no delegate while the connection is down" || fail "delegate written before the connection is up"

if PATH="$real_path" command -v dnsmasq > /dev/null; then
  PATH="$real_path" dnsmasq --test --conf-file="$root/run/dnsmasq.conf" 2> "$root/dnsmasq-test" && ok "dnsmasq accepts the config" || fail "dnsmasq refuses the config: $(cat "$root/dnsmasq-test")"
fi

run add lab --connection lab --dns 192.168.7.1 lab.example.net > /dev/null
expect_line "$root/etc/lab.conf" "slot=1" "the second tunnel takes slot 1"
expect_call "ip -4 rule add priority 5000 fwmark 673 lookup 867" "the second tunnel has its own mark and table"
expect_line "$root/run/ruleset.nft" "  set slot1 { type ipv4_addr; }" "the second tunnel has its own set"

: > "$calls"
CONNECTION_ID="Home wifi" run dispatch wlan0 up
[ ! -s "$calls" ] && ok "another connection is left alone" || fail "another connection triggered: $(cat "$calls")"

CONNECTION_ID="Office VPN" VPN_IP_IFACE=tun3 run dispatch wlan0 vpn-up
expect_call "ip -4 route replace default dev tun3 table 866" "vpn-up routes the tunnel's table through the VPN interface"
expect_call "resolvectl domain tun3 " "vpn-up drops the link's own routing domains"
expect_call "systemctl reload systemd-resolved.service" "vpn-up reloads the resolver"
expect_line "$root/delegates/split-tunnel-office.dns-delegate" "DNS=127.0.0.2" "the delegate points at dnsmasq"
expect_line "$root/delegates/split-tunnel-office.dns-delegate" "Domains=~example.com ~example.org " "the delegate routes only the tunnel's domains"
run ls | grep -q "^office · Office VPN · up on tun3 · " && ok "ls shows the tunnel up" || fail "ls shows the tunnel up: $(run ls)"

: > "$calls"
run dispatch wlan0 dns-change
expect_call "resolvectl domain tun3 " "a DNS change drops the link's routing domains again"

: > "$calls"
STUB_GONE_INTERFACE=tun3 run dispatch wlan0 dns-change
! called "resolvectl domain tun3 " && ok "a DNS change leaves an interface that is gone alone" || fail "a DNS change touched an interface that is gone"

run add office --connection "Office VPN" --dns 10.20.98.97 example.com > /dev/null
expect_line "$root/etc/office.conf" "slot=0" "changing a tunnel keeps its slot"
expect_line "$root/delegates/split-tunnel-office.dns-delegate" "Domains=~example.com " "changing an active tunnel rewrites its delegate"

CONNECTION_ID="Office VPN" run dispatch tun3 vpn-down
[ ! -e "$root/delegates/split-tunnel-office.dns-delegate" ] && ok "vpn-down removes the delegate" || fail "vpn-down left the delegate"
run ls | grep -q "^office · Office VPN · down · " && ok "ls shows the tunnel down" || fail "ls shows the tunnel down"

: > "$calls"
run rm office
[ ! -e "$root/etc/office.conf" ] && ok "rm deletes the tunnel" || fail "rm left the tunnel"
expect_call "ip -4 route flush table 866" "rm empties the tunnel's table"
! called "ip -4 rule add priority 5000 fwmark 672 lookup 866" && ok "rm drops the tunnel's rule" || fail "rm kept the tunnel's rule"
run add third --connection third --dns 10.0.0.1 third.example.com > /dev/null
expect_line "$root/etc/third.conf" "slot=0" "a freed slot is reused"

: > "$calls"
run rm third
run rm lab
expect_call "systemctl stop split-tunnel-dnsmasq.service" "dnsmasq stops with no tunnel left"

refused() {
  local why="$1"; shift
  if run "$@" > /dev/null 2>&1; then fail "$why"; else ok "$why"; fi
}
refused "a name with a slash is refused" add ../x --connection c --dns 10.0.0.1 a.example.com
refused "a DNS name instead of an address is refused" add x --connection c --dns dns.example.com a.example.com
refused "a domain with a slash is refused" add x --connection c --dns 10.0.0.1 a.example.com/evil
refused "a tunnel without a domain is refused" add x --connection c --dns 10.0.0.1
refused "a tunnel without a connection is refused" add x --dns 10.0.0.1 a.example.com
refused "removing an unknown tunnel is refused" rm nope
[ -z "$(ls "$root/etc")" ] && ok "refused tunnels leave no file" || fail "refused tunnels left $(ls "$root/etc")"

if [ "$failures" -gt 0 ]; then
  echo "$failures failed" >&2
  exit 1
fi
echo "all passed"

# split-tunnel

Sends the traffic for chosen domains, and their subdomains, through a NetworkManager
connection (a VPN), so those services see the VPN's public address. Everything else keeps
the normal uplink. Routing follows DNS answers, not fixed address ranges.

Module: `modules/desktop/networking/split-tunnel/` (`flake.nixosModules.splitTunnel`,
imported by `workProfile`). The Nix config holds the mechanism only. Which connection
carries which domains is set on the machine and kept in `/etc/split-tunnel/<name>.conf`,
so no tunnel, domain or address is in this repo.

## Setting a tunnel up

```bash
sudo split-tunnel add <name> --connection "<NetworkManager connection>" --dns <IPv4> <domain>...
nmcli connection down "<connection>" && nmcli connection up "<connection>"
split-tunnel ls
sudo split-tunnel rm <name>
```

- `--connection` is the name `nmcli connection show` prints.
- `--dns` is the DNS server reached through the tunnel. It answers for the domains
  while the connection is up.
- `add` on an existing name replaces its connection, DNS and domains.
- The connection needs a route to that DNS server and must not take the default route
  (`ipv4.never-default yes`).

## How it works

```mermaid
flowchart LR
    app[program] --> resolved[systemd-resolved]
    resolved -->|tunnel domains, connection up| dnsmasq[dnsmasq 127.0.0.2]
    resolved -->|everything else| dnscrypt[dnscrypt-proxy]
    dnsmasq -->|asks| vpndns[DNS behind the tunnel]
    dnsmasq -->|adds answers| set[nft set of the tunnel]
    app -->|packet to an address in the set| mark[mark]
    mark --> rule[ip rule: mark to the tunnel's table]
    rule --> vpn[VPN interface, masqueraded]
```

- `split-tunnel apply` (the `split-tunnel` service at boot, and every `add` and `rm`)
  writes `/run/split-tunnel/dnsmasq.conf` and the nftables table `inet split_tunnel`,
  and adds one `ip rule` per tunnel at priority 5000.
- Each tunnel has a slot, kept in its file. Slot `n` uses the set `slot<n>`, the mark
  `672 + n` (0x2a0) and the routing table `866 + n`. Tailscale's marks use the mask
  0xff0000 and its rules sit at 5210 and above, so neither overlaps.
- `split-tunnel-dnsmasq` listens only on 127.0.0.2, asks each tunnel's DNS server for
  that tunnel's domains, drops AAAA answers (the tunnels are IPv4 only) and adds every
  address it returns to the tunnel's set. It runs unprivileged with `CAP_NET_ADMIN`,
  which writing to the set needs. It runs only while a tunnel exists.
- The NetworkManager dispatcher calls `split-tunnel dispatch`. When a tunnel's
  connection comes up it points the tunnel's table at the connection's interface,
  writes a systemd-resolved DNS delegate for the domains to 127.0.0.2 in
  `/run/systemd/dns-delegate.d/`, and clears the routing domains NetworkManager put
  on the link. When it goes down the delegate is removed.
- The table is separate from the NixOS iptables firewall, which is left as it is.
  `networking.nftables` stays off.

## Decisions

- **Tunnels are machine state, not Nix options.** The connection profiles are already
  mutable NetworkManager keyfiles outside Nix, and the domains and addresses of an
  employer's network do not belong in a shared config.
- **Masquerade on the mark.** A packet picks its source address before the mark
  reroutes it, so it would leave the VPN interface with the uplink's address. The
  masquerade rule matches the mark, so no interface name is fixed.
- **The link's routing domains are cleared at runtime.** With them in place
  systemd-resolved would also ask the tunnel's DNS server directly on the link, and an
  answer from there never reaches the set. The dispatcher clears them on connect and
  again on every `dns-change`, so the connection profile needs no edit.
- **The resolver's cache is flushed** on every change, since an answer served from
  the cache does not pass dnsmasq and adds nothing to the set.
- **A delegate, not a dnscrypt-proxy forwarding rule.** The delegate exists only while
  the connection is up, so with the VPN down the domains resolve publicly as before.

## Limits

- A program that bypasses the system resolver (a browser's own DNS over HTTPS) is not
  routed.
- Another site on the same address as a tunnelled host is tunnelled too.
- With the connection down the traffic leaves through the normal uplink.
- Addresses a program resolved before the connection came up, and connections already
  open, stay on the uplink until the name is looked up again.
- The sets are emptied by every `add`, `rm` and boot, and fill again on the next
  lookup.
- IPv4 only.

## Checking a tunnel

With the connection up, and `<domain>` one of the tunnel's:

```bash
split-tunnel ls
resolvectl query <domain>
sudo nft list table inet split_tunnel
ip route get <an address from the set> mark 672
curl https://checkip.amazonaws.com
```

The set holds the address `resolvectl` printed, `ip route get` names the VPN interface,
and `checkip` still shows the uplink's address.

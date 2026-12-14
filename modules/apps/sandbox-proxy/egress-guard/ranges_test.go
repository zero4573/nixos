package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"testing"
)

func resolvingTo(names map[string][]string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		var addrs []netip.Addr
		for _, a := range names[host] {
			addrs = append(addrs, netip.MustParseAddr(a))
		}
		if len(addrs) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		return addrs, nil
	}
}

var rangeNames = map[string][]string{
	"inside.example":  {"203.0.113.9", "10.20.98.15"},
	"outside.example": {"203.0.113.9"},
}

func TestAddressRangesGrantFullAccess(t *testing.T) {
	p, err := newPolicy(config{FullAccess: []string{"10.20.0.0/16", "192.0.2.7", "api.anthropic.com"}})
	if err != nil {
		t.Fatal(err)
	}
	p.lookup = resolvingTo(rangeNames)
	cases := []struct {
		method, target, rule, address string
		allow                         bool
	}{
		{"POST", "http://10.20.98.15/x", "full-access-range", "10.20.98.15", true},
		{"POST", "https://192.0.2.7/x", "full-access-range", "192.0.2.7", true},
		{"POST", "https://inside.example/x", "full-access-range", "10.20.98.15", true},
		{"POST", "https://api.anthropic.com/v1/messages", "full-access", "", true},
		{"POST", "https://outside.example/x", "method", "", false},
		{"GET", "https://outside.example/x", "read", "", true},
		{"GET", "http://10.21.0.1/", "address", "", false},
		{"GET", "http://192.0.2.8/", "address", "", false},
	}
	for _, c := range cases {
		request, err := http.NewRequest(c.method, c.target, nil)
		if err != nil {
			t.Fatal(err)
		}
		got := p.decide(request.URL.Hostname(), request)
		if got.allowed != c.allow || got.rule != c.rule || got.address != c.address {
			t.Errorf("%s %s: allowed=%v rule=%s address=%q, want allowed=%v rule=%s address=%q",
				c.method, c.target, got.allowed, got.rule, got.address, c.allow, c.rule, c.address)
		}
	}
	if unblock := p.unblock("10.21.0.1"); !strings.Contains(unblock, "sandbox-proxy allow web add 10.21.0.1") || !strings.Contains(unblock, "10.21.0.0/24") {
		t.Errorf("unblock for an address: %s", unblock)
	}
}

func TestAddressRangeEntriesAreChecked(t *testing.T) {
	for _, cfg := range []config{
		{FullAccess: []string{"10.20.0.0/33"}},
		{FullAccess: []string{"10.20.0.0/16x"}},
		{SSHAccess: []string{"10.20.0.256"}},
	} {
		if _, err := newPolicy(cfg); err == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
	if _, err := newPolicy(config{FullAccess: []string{"10.20.0.0/16", "2001:db8::/32"}, SSHAccess: []string{"10.20.98.15", "10.0.0.0/8"}}); err != nil {
		t.Errorf("refused address ranges: %v", err)
	}
}

func TestSSHToAnAddressRangeIsRelayedToTheCheckedAddress(t *testing.T) {
	guarded, server := startSSHGuard(t, false, config{SSHAccess: []string{"10.20.98.0/24"}})
	guarded.guard.policy.lookup = resolvingTo(rangeNames)

	for _, host := range []string{"10.20.98.15", "inside.example"} {
		if _, err := connectFor(t, guarded, host, "22"); err != nil {
			t.Fatalf("ssh to %s: %v", host, err)
		}
	}
	if asked := server.dialsAsked(); len(asked) != 2 || asked[0] != "10.20.98.15:22" || asked[1] != "10.20.98.15:22" {
		t.Fatalf("the guard dialed %v", asked)
	}
	for _, target := range []struct{ host, unblock string }{
		{"10.20.51.13", "sandbox-proxy allow ssh add 10.20.51.13"},
		{"outside.example", "sandbox-proxy allow ssh add outside.example"},
	} {
		_, err := connectFor(t, guarded, target.host, "22")
		if err == nil || !strings.Contains(err.Error(), target.unblock) {
			t.Fatalf("ssh to %s: %v", target.host, err)
		}
	}
	if asked := server.dialsAsked(); len(asked) != 2 {
		t.Fatalf("a refused connection was dialed: %v", asked)
	}
}

func TestTLSToAnAddressInARangeIsSplicedToThatAddress(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{Address: "172.30.97.2", FullAccess: []string{"127.0.0.0/8"}}, site)
	var asked []string
	guarded.guard.dial = func(network, address string) (net.Conn, error) {
		asked = append(asked, address)
		return net.Dial(network, site.hostport())
	}

	conn, err := tls.Dial("tcp", guarded.listeners.secure.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("a handshake to an address in a range: %v", err)
	}
	conn.Close()
	if len(asked) != 1 || asked[0] != "127.0.0.1:443" {
		t.Fatalf("the guard dialed %v", asked)
	}
}

package main

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"slices"
	"testing"
)

func resolverAt(network, address string) *net.Resolver {
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}}
}

func TestEveryNameResolvesToTheGuardButTheLocalOnes(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{Address: "172.30.97.2", LocalNames: map[string]string{"registry-proxy": "172.30.97.3"}}, site)
	transports := map[string]string{
		"udp": guarded.listeners.dnsPackets.LocalAddr().String(),
		"tcp": guarded.listeners.dnsStreams.Addr().String(),
	}
	want := map[string]string{
		"github.com":      "172.30.97.2",
		"exfil.example.":  "172.30.97.2",
		"Registry-Proxy.": "172.30.97.3",
	}
	for network, address := range transports {
		resolver := resolverAt(network, address)
		for name, ip := range want {
			got, err := resolver.LookupHost(context.Background(), name)
			if err != nil {
				t.Fatalf("%s lookup of %s: %v", network, name, err)
			}
			if !slices.Equal(got, []string{ip}) {
				t.Errorf("%s lookup of %s: %v, want only %s", network, name, got, ip)
			}
		}
	}
}

func TestAMalformedQueryIsRefusedOrDropped(t *testing.T) {
	r, err := newResolver("172.30.97.2", nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply := r.answer([]byte{0, 1, 0}); reply != nil {
		t.Errorf("a truncated header was answered: %v", reply)
	}
	compressed := []byte{0, 7, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0xc0, 12, 0, 1, 0, 1}
	reply := r.answer(compressed)
	if len(reply) != dnsHeaderBytes || reply[0] != 0 || reply[1] != 7 || reply[3]&0x0f != dnsRcodeFormErr {
		t.Errorf("a compressed question was answered %v, want FORMERR", reply)
	}
}

func TestANewResolverChecksItsAddresses(t *testing.T) {
	if _, err := newResolver("", nil); err == nil {
		t.Error("a guard with no address was accepted")
	}
	if _, err := newResolver("172.30.97.2", map[string]string{"registry-proxy": "registry"}); err == nil {
		t.Error("a local name mapped to a name was accepted")
	}
}

func TestTLSWithoutAServerNameIsClosed(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{}, site)

	conn, err := tls.Dial("tcp", guarded.listeners.secure.Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err == nil {
		conn.Close()
		t.Fatal("a handshake that names no server completed")
	}
	if seen := site.requests(); len(seen) != 0 {
		t.Fatalf("the upstream saw %+v", seen)
	}
}

func TestRefusalsAreServedOnlyAtTheGuardsOwnAddress(t *testing.T) {
	site := newUpstream(t, false)
	guarded := startGuard(t, config{}, site)

	if status, body := send(t, guarded.client(), "GET", "http://example.com/refusals", "", ""); status != 200 || body != "upstream says hello" {
		t.Fatalf("GET /refusals of another host: %d %q, want it forwarded", status, body)
	}
	if status, _ := send(t, guarded.client(), "GET", guarded.url()+"/elsewhere", "", ""); status != http.StatusNotFound {
		t.Fatalf("another path at the guard's address: %d, want 404", status)
	}
	if seen := site.requests(); len(seen) != 1 || seen[0].Path != "/refusals" {
		t.Fatalf("the upstream saw %+v", seen)
	}
}

func TestAPushOwnersPushIsForwardedAndAnotherOwnersIsRefused(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{PathAccess: []string{"example.com/zero4573"}, GitFetchHosts: []string{"example.com"}}, site)
	receivePack := "application/x-git-receive-pack-request"

	if status, body := send(t, guarded.client(), "POST", "https://example.com/zero4573/repo.git/git-receive-pack", receivePack, "pack"); status != http.StatusOK {
		t.Fatalf("a push under the push owner: %d %q, want it forwarded", status, body)
	}
	if status, _ := send(t, guarded.client(), "POST", "https://example.com/other/repo.git/git-receive-pack", receivePack, "pack"); status != http.StatusForbidden {
		t.Fatalf("a push to another owner: %d, want 403", status)
	}
	seen := site.requests()
	if len(seen) != 1 || seen[0].Host != "example.com" || seen[0].Path != "/zero4573/repo.git/git-receive-pack" || seen[0].Body != "pack" {
		t.Fatalf("the upstream saw %+v, want only the push owner's push", seen)
	}
}

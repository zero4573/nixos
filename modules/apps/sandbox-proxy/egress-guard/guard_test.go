package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type seenRequest struct {
	Method string
	Host   string
	Path   string
	Body   string
}

type upstream struct {
	server *httptest.Server
	mu     sync.Mutex
	seen   []seenRequest
}

func (u *upstream) requests() []seenRequest {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]seenRequest(nil), u.seen...)
}

func (u *upstream) hostport() string { return u.server.Listener.Addr().String() }

func newUpstream(t *testing.T, secure bool) *upstream {
	t.Helper()
	u := &upstream{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.seen = append(u.seen, seenRequest{Method: r.Method, Host: r.Host, Path: r.URL.Path, Body: string(body)})
		u.mu.Unlock()
		io.WriteString(w, "upstream says hello")
	})
	if secure {
		u.server = httptest.NewTLSServer(handler)
	} else {
		u.server = httptest.NewServer(handler)
	}
	t.Cleanup(u.server.Close)
	return u
}

type syncedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncedBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncedBuffer) entries(t *testing.T) []entry {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var entries []entry
	for _, line := range strings.Split(strings.TrimSpace(s.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var e entry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		entries = append(entries, e)
	}
	return entries
}

type running struct {
	guard     *guard
	listeners listeners
	roots     *x509.CertPool
	journal   *syncedBuffer
}

func (r running) client() *http.Client { return r.clientTrusting(r.roots) }

func (r running) clientTrusting(roots *x509.CertPool) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:     r.resolvedToTheGuard,
		TLSClientConfig: &tls.Config{RootCAs: roots},
	}}
}

func (r running) resolvedToTheGuard(ctx context.Context, network, address string) (net.Conn, error) {
	listener := r.listeners.plain
	if _, port, _ := net.SplitHostPort(address); port == "443" {
		listener = r.listeners.secure
	}
	return (&net.Dialer{}).DialContext(ctx, network, listener.Addr().String())
}

func (r running) url() string { return "http://" + r.listeners.plain.Addr().String() }

func startGuard(t *testing.T, cfg config, site *upstream) running {
	t.Helper()
	return startGuardIn(t, false, cfg, site)
}

func startGuardIn(t *testing.T, logOnly bool, cfg config, site *upstream) running {
	t.Helper()
	dir := t.TempDir()
	if err := createAuthority(dir); err != nil {
		t.Fatal(err)
	}
	authority, err := loadAuthority(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Address = cmp.Or(cfg.Address, "127.0.0.1")
	cfg.LogOnly = logOnly
	cfg.DNSListen, cfg.HTTPListen, cfg.TLSListen = "127.0.0.1:0", "127.0.0.1:0", "127.0.0.1:0"
	journal := &syncedBuffer{}
	g, err := newGuard(cfg, authority, journal)
	if err != nil {
		t.Fatal(err)
	}
	upstreamRoots := x509.NewCertPool()
	if site.server.TLS != nil {
		upstreamRoots.AddCert(site.server.Certificate())
	}
	toSite := func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, site.hostport())
	}
	g.transport = &http.Transport{DialContext: toSite, TLSClientConfig: &tls.Config{RootCAs: upstreamRoots}}
	g.dial = func(network, _ string) (net.Conn, error) { return net.Dial(network, site.hostport()) }
	l, err := listen(cfg)
	if err != nil {
		t.Fatal(err)
	}
	go g.serve(l)
	t.Cleanup(func() {
		l.dnsPackets.Close()
		l.dnsStreams.Close()
		l.plain.Close()
		l.secure.Close()
	})
	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(authority.cert)
	return running{guard: g, listeners: l, roots: clientRoots, journal: journal}
}

func send(t *testing.T, client *http.Client, method, target, contentType, body string) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	request, err := http.NewRequest(method, target, reader)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, target, err)
	}
	defer response.Body.Close()
	text, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(text)
}

func TestAReadIsForwardedAndAWriteIsRefused(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{}, site)
	client, journal := guarded.client(), guarded.journal
	base := "https://example.com"

	if status, body := send(t, client, "GET", base+"/docs/page?q=1", "", ""); status != 200 || body != "upstream says hello" {
		t.Fatalf("GET through the guard: %d %q", status, body)
	}
	if status, _ := send(t, client, "HEAD", base+"/docs/page", "", ""); status != 200 {
		t.Fatalf("HEAD through the guard: %d", status)
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		status, body := send(t, client, method, base+"/team/project.git/git-receive-pack", "application/x-git-receive-pack-request", "the repository")
		if status != http.StatusForbidden {
			t.Errorf("%s through the guard: %d, want 403", method, status)
		}
		if !strings.Contains(body, "sandbox-proxy egress-allow add example.com") {
			t.Errorf("%s refusal does not say how it is allowed: %q", method, body)
		}
	}
	if status, _ := send(t, client, "GET", base+"/search", "", "smuggled in a body"); status != http.StatusForbidden {
		t.Errorf("GET with a body: %d, want 403", status)
	}
	if status, _ := send(t, client, "GET", base+"/?"+strings.Repeat("a", defaultMaxURLBytes), "", ""); status != http.StatusForbidden {
		t.Errorf("GET with an oversized URL: %d, want 403", status)
	}

	seen := site.requests()
	if len(seen) != 2 || seen[0].Method != "GET" || seen[0].Path != "/docs/page" || seen[1].Method != "HEAD" {
		t.Fatalf("the upstream saw %+v, want only the GET and the HEAD", seen)
	}
	rules := map[string]int{}
	for _, e := range journal.entries(t) {
		rules[e.Action+"/"+e.Rule]++
	}
	want := map[string]int{"allow/read": 2, "deny/method": 4, "deny/body": 1, "deny/url-size": 1}
	for key, count := range want {
		if rules[key] != count {
			t.Errorf("log has %d of %s, want %d (all: %v)", rules[key], key, count, rules)
		}
	}
}

func TestOversizedHeadersAndUpgradesAreRefused(t *testing.T) {
	site := newUpstream(t, true)
	client := startGuard(t, config{}, site).client()

	cases := map[string]http.Header{
		"oversized headers": {"X-Data": {strings.Repeat("a", defaultMaxHeaderBytes)}},
		"websocket upgrade": {"Connection": {"Upgrade"}, "Upgrade": {"websocket"}},
	}
	for name, header := range cases {
		request, _ := http.NewRequest("GET", "https://example.com"+"/", nil)
		request.Header = header
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, response.StatusCode)
		}
	}
	if seen := site.requests(); len(seen) != 0 {
		t.Fatalf("the upstream saw %+v", seen)
	}
}

func TestTheUpstreamHostIsTheServerNameTheClientAsked(t *testing.T) {
	site := newUpstream(t, true)
	client := startGuard(t, config{}, site).client()

	request, _ := http.NewRequest("GET", "https://example.com"+"/", nil)
	request.Host = "fronted.example"
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	seen := site.requests()
	if len(seen) != 1 || seen[0].Host != "example.com" {
		t.Fatalf("the upstream saw %+v, want the server name of the TLS handshake", seen)
	}
}

func TestAFullAccessHostIsSplicedUntouched(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{FullAccess: []string{"example.com"}}, site)
	upstreamRoots := x509.NewCertPool()
	upstreamRoots.AddCert(site.server.Certificate())
	client := guarded.clientTrusting(upstreamRoots)

	status, body := send(t, client, "POST", "https://example.com/upload", "application/json", `{"all":"methods"}`)
	if status != 200 || body != "upstream says hello" {
		t.Fatalf("POST to a full-access host: %d %q", status, body)
	}
	seen := site.requests()
	if len(seen) != 1 || seen[0].Method != "POST" || seen[0].Body != `{"all":"methods"}` {
		t.Fatalf("the upstream saw %+v", seen)
	}
	entries := guarded.journal.entries(t)
	if len(entries) != 1 || entries[0].Action != "tunnel" || entries[0].Host != "example.com" {
		t.Fatalf("log: %+v", entries)
	}
}

func TestLogOnlyForwardsWhatItWouldRefuse(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuardIn(t, true, config{}, site)
	client, journal := guarded.client(), guarded.journal

	if status, _ := send(t, client, "POST", "https://example.com"+"/api", "application/json", "{}"); status != 200 {
		t.Fatalf("POST in log-only mode: %d, want 200", status)
	}
	if seen := site.requests(); len(seen) != 1 || seen[0].Body != "{}" {
		t.Fatalf("the upstream saw %+v", seen)
	}
	entries := journal.entries(t)
	if len(entries) != 1 || entries[0].Action != "would-deny" || entries[0].Rule != "method" || entries[0].Method != "POST" {
		t.Fatalf("log: %+v", entries)
	}
}

func TestPlainHTTPFollowsTheSameRules(t *testing.T) {
	site := newUpstream(t, false)
	client := startGuard(t, config{}, site).client()

	if status, _ := send(t, client, "GET", "http://example.com"+"/page", "", ""); status != 200 {
		t.Fatalf("plain GET: %d", status)
	}
	if status, _ := send(t, client, "PUT", "http://example.com"+"/page", "text/plain", "data"); status != http.StatusForbidden {
		t.Fatalf("plain PUT: %d, want 403", status)
	}
	if seen := site.requests(); len(seen) != 1 {
		t.Fatalf("the upstream saw %+v", seen)
	}
}

func decideFor(t *testing.T, cfg config, method, target string, header http.Header) verdict {
	t.Helper()
	p, err := newPolicy(cfg)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	if method == "POST" || method == "PUT" {
		request.ContentLength = 10
	}
	if header != nil {
		request.Header = header
	}
	return p.decide(request.URL.Hostname(), request)
}

func TestPolicy(t *testing.T) {
	cfg := config{
		FullAccess:    []string{"*.timeplay.me", "api.anthropic.com"},
		PathAccess:    []string{"github.com/Zero4573", "bitbucket.org/streamsix/"},
		GitFetchHosts: []string{"github.com", "bitbucket.org"},
	}
	uploadPack := http.Header{"Content-Type": {"application/x-git-upload-pack-request"}}
	receivePack := http.Header{"Content-Type": {"application/x-git-receive-pack-request"}}
	cases := []struct {
		method string
		target string
		header http.Header
		rule   string
		allow  bool
	}{
		{"POST", "https://api.anthropic.com/v1/messages", nil, "full-access", true},
		{"DELETE", "https://a.b.timeplay.me/x", nil, "full-access", true},
		{"POST", "https://timeplay.me/x", nil, "method", false},
		{"POST", "https://eviltimeplay.me/x", nil, "method", false},
		{"POST", "https://api.anthropic.com.evil.example/v1/messages", nil, "method", false},
		{"GET", "https://example.org/anything", nil, "read", true},
		{"POST", "https://github.com/zero4573/repo.git/git-receive-pack", receivePack, "path-access", true},
		{"POST", "https://GitHub.com/ZERO4573/repo/issues", nil, "path-access", true},
		{"POST", "https://github.com/zero4573.git/git-receive-pack", receivePack, "path-access", true},
		{"POST", "https://github.com/zero4573x/repo.git/git-receive-pack", receivePack, "method", false},
		{"POST", "https://github.com/other/repo.git/git-receive-pack", receivePack, "method", false},
		{"POST", "https://github.com/other/../zero4573/repo.git/git-receive-pack", receivePack, "method", false},
		{"POST", "https://github.com/other/%2e%2e/zero4573/repo.git/git-receive-pack", receivePack, "method", false},
		{"POST", "https://github.com/other/..%2fzero4573/repo.git/git-receive-pack", receivePack, "method", false},
		{"POST", "https://gitcopies.com/zero4573/repo.git/git-receive-pack", receivePack, "method", false},
		{"POST", "https://bitbucket.org/streamsix/repo.git/git-receive-pack", receivePack, "path-access", true},
		{"POST", "https://github.com/other/repo.git/git-upload-pack", uploadPack, "git-fetch", true},
		{"POST", "https://github.com/other/repo.git/git-upload-pack", nil, "method", false},
		{"POST", "https://gitcopies.com/team/project.git/git-upload-pack", uploadPack, "method", false},
		{"POST", "https://github.com/other/repo.git/git-upload-pack/extra", uploadPack, "method", false},
		{"GET", "https://gitcopies.com/team/project.git/info/refs?service=git-receive-pack", nil, "read", true},
	}
	for _, c := range cases {
		got := decideFor(t, cfg, c.method, c.target, c.header)
		if got.allowed != c.allow || got.rule != c.rule {
			t.Errorf("%s %s: allowed=%v rule=%s, want allowed=%v rule=%s", c.method, c.target, got.allowed, got.rule, c.allow, c.rule)
		}
	}
}

func TestConfigEntriesAreChecked(t *testing.T) {
	bad := []config{
		{FullAccess: []string{"*"}},
		{FullAccess: []string{"*.com.*"}},
		{FullAccess: []string{"https://example.org"}},
		{FullAccess: []string{"localhost"}},
		{PathAccess: []string{"github.com"}},
		{PathAccess: []string{"github.com/"}},
		{PathAccess: []string{"github.com/a/../b"}},
		{GitFetchHosts: []string{"git@github.com"}},
	}
	for _, cfg := range bad {
		if _, err := newPolicy(cfg); err == nil {
			t.Errorf("accepted %+v", cfg)
		}
	}
}

func TestALeafIsSignedByTheAuthorityForTheHost(t *testing.T) {
	dir := t.TempDir()
	if err := createAuthority(dir); err != nil {
		t.Fatal(err)
	}
	first, err := loadAuthority(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := createAuthority(dir); err != nil {
		t.Fatal(err)
	}
	second, _ := loadAuthority(filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key"))
	if !first.cert.Equal(second.cert) {
		t.Fatal("init-ca replaced an existing authority")
	}
	leaf, err := first.leafFor("example.org")
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(first.cert)
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "example.org"}); err != nil {
		t.Fatal(err)
	}
	if _, err := leaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "other.example"}); err == nil {
		t.Fatal("the leaf is valid for another host")
	}
	again, _ := first.leafFor("example.org")
	if again != leaf {
		t.Fatal("a fresh leaf was minted for a cached host")
	}
}

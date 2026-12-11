package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"time"
)

type entry struct {
	Time   string `json:"time"`
	Action string `json:"action"`
	Rule   string `json:"rule"`
	Method string `json:"method"`
	Host   string `json:"host"`
	Path   string `json:"path,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type journal struct {
	mu  sync.Mutex
	out io.Writer
}

const loggedPathBytes = 200

func (j *journal) record(e entry) {
	e.Time = time.Now().UTC().Format(time.RFC3339)
	if len(e.Path) > loggedPathBytes {
		e.Path = e.Path[:loggedPathBytes]
	}
	line, err := json.Marshal(e)
	if err != nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.out.Write(append(line, '\n'))
}

type guard struct {
	policy    *policy
	authority *authority
	logOnly   bool
	journal   *journal
	ledger    *ledger
	transport http.RoundTripper
	dial      func(network, address string) (net.Conn, error)
}

func newGuard(cfg config, authority *authority, out io.Writer, logOnly bool) (*guard, error) {
	policy, err := newPolicy(cfg)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	return &guard{
		policy:    policy,
		authority: authority,
		logOnly:   logOnly,
		journal:   &journal{out: out},
		ledger:    newLedger(),
		transport: &http.Transport{
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   30 * time.Second,
			ResponseHeaderTimeout: 10 * time.Minute,
			IdleConnTimeout:       90 * time.Second,
		},
		dial: dialer.Dial,
	}, nil
}

func (g *guard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		g.connect(w, r)
		return
	}
	if !r.URL.IsAbs() && r.Method == http.MethodGet && r.URL.Path == refusalsPath {
		g.serveRefusals(w, r)
		return
	}
	if !r.URL.IsAbs() || r.URL.Scheme != "http" {
		http.Error(w, "egress-guard: this is a proxy, ask it for an absolute http:// URL or CONNECT", http.StatusBadRequest)
		return
	}
	g.forward(w, r, "http", r.URL.Host)
}

func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

func (g *guard) forward(w http.ResponseWriter, r *http.Request, scheme, hostport string) {
	host := hostOnly(hostport)
	verdict := g.policy.decide(host, r)
	action := "allow"
	switch {
	case !verdict.allowed && g.logOnly:
		action = "would-deny"
	case !verdict.allowed:
		action = "deny"
	}
	g.journal.record(entry{Action: action, Rule: verdict.rule, Method: r.Method, Host: hostport, Path: r.URL.Path, Reason: verdict.reason})
	if action == "deny" {
		unblock := g.policy.unblock(host)
		if !g.policy.isQuiet(host) {
			g.ledger.note(hostOnly(r.RemoteAddr), refusal{Method: r.Method, Host: strings.ToLower(host), Rule: verdict.rule, Reason: verdict.reason, Unblock: unblock})
		}
		http.Error(w, refusalBody(verdict.reason, unblock), http.StatusForbidden)
		return
	}
	proxy := &httputil.ReverseProxy{
		Transport:     g.transport,
		FlushInterval: -1,
		Rewrite: func(out *httputil.ProxyRequest) {
			out.Out.URL.Scheme = scheme
			out.Out.URL.Host = hostport
			out.Out.Host = hostport
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "egress-guard: "+hostport+": "+err.Error(), http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

func (g *guard) connect(w http.ResponseWriter, r *http.Request) {
	hostport := r.Host
	host, port, err := net.SplitHostPort(hostport)
	if err != nil || host == "" || port == "" {
		http.Error(w, "egress-guard: CONNECT needs host:port", http.StatusBadRequest)
		return
	}
	hijacker, canHijack := w.(http.Hijacker)
	if !canHijack {
		http.Error(w, "egress-guard: this connection cannot be tunnelled", http.StatusInternalServerError)
		return
	}
	if g.policy.hasFullAccess(host) {
		g.tunnel(w, hijacker, hostport)
		return
	}
	client, _, err := hijacker.Hijack()
	if err != nil {
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		client.Close()
		return
	}
	g.intercept(client, host, hostport)
}

func (g *guard) tunnel(w http.ResponseWriter, hijacker http.Hijacker, hostport string) {
	upstream, err := g.dial("tcp", hostport)
	if err != nil {
		g.journal.record(entry{Action: "error", Rule: "full-access", Method: http.MethodConnect, Host: hostport, Reason: err.Error()})
		http.Error(w, "egress-guard: "+hostport+": "+err.Error(), http.StatusBadGateway)
		return
	}
	client, buffered, err := hijacker.Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	g.journal.record(entry{Action: "tunnel", Rule: "full-access", Method: http.MethodConnect, Host: hostport})
	io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n")
	var once sync.Once
	closeBoth := func() { client.Close(); upstream.Close() }
	go func() {
		io.Copy(upstream, buffered)
		once.Do(closeBoth)
	}()
	io.Copy(client, upstream)
	once.Do(closeBoth)
}

type singleConnListener struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	var conn net.Conn
	l.once.Do(func() { conn = l.conn })
	if conn != nil {
		return conn, nil
	}
	<-l.done
	return nil, errors.New("the intercepted connection was served")
}

func (l *singleConnListener) Close() error   { return nil }
func (l *singleConnListener) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotifyingConn struct {
	net.Conn
	once   sync.Once
	closed chan struct{}
}

func (c *closeNotifyingConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func (g *guard) intercept(client net.Conn, host, hostport string) {
	secured := tls.Server(client, &tls.Config{
		NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return g.authority.leafFor(strings.ToLower(host))
		},
	})
	done := make(chan struct{})
	conn := &closeNotifyingConn{Conn: secured, closed: done}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			g.forward(w, r, "https", hostport)
		}),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	server.Serve(&singleConnListener{conn: conn, done: done})
}

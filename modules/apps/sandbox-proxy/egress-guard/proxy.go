package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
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
	address   string
	resolver  *resolver
	journal   *journal
	ledger    *ledger
	transport http.RoundTripper
	dial      func(network, address string) (net.Conn, error)
}

func newGuard(cfg config, authority *authority, out io.Writer) (*guard, error) {
	policy, err := newPolicy(cfg)
	if err != nil {
		return nil, err
	}
	resolver, err := newResolver(cfg.Address, cfg.LocalNames)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 30 * time.Second}
	return &guard{
		policy:    policy,
		authority: authority,
		logOnly:   cfg.LogOnly,
		address:   cfg.Address,
		resolver:  resolver,
		journal:   &journal{out: out},
		ledger:    newLedger(),
		transport: &http.Transport{
			DialContext:           dialPinned(dialer.DialContext),
			ForceAttemptHTTP2:     true,
			TLSHandshakeTimeout:   30 * time.Second,
			ResponseHeaderTimeout: 10 * time.Minute,
			IdleConnTimeout:       90 * time.Second,
		},
		dial: dialer.Dial,
	}, nil
}

type pinnedAddress struct{}

func dialPinned(dial func(ctx context.Context, network, address string) (net.Conn, error)) func(ctx context.Context, network, address string) (net.Conn, error) {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if pinned, ok := ctx.Value(pinnedAddress{}).(string); ok {
			if _, port, err := net.SplitHostPort(address); err == nil {
				address = net.JoinHostPort(pinned, port)
			}
		}
		return dial(ctx, network, address)
	}
}

func hostOnly(hostport string) string {
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		return host
	}
	return hostport
}

func (g *guard) forward(w http.ResponseWriter, r *http.Request, scheme, host string) {
	verdict := g.policy.decide(host, r)
	action := "allow"
	switch {
	case !verdict.allowed && g.logOnly:
		action = "would-deny"
	case !verdict.allowed:
		action = "deny"
	}
	g.journal.record(entry{Action: action, Rule: verdict.rule, Method: r.Method, Host: host, Path: r.URL.Path, Reason: verdict.reason})
	if action == "deny" {
		unblock := g.policy.unblock(host)
		if !g.policy.isQuiet(host) {
			g.ledger.note(hostOnly(r.RemoteAddr), refusal{Method: r.Method, Host: host, Rule: verdict.rule, Reason: verdict.reason, Unblock: unblock})
		}
		http.Error(w, refusalBody(verdict.reason, unblock), http.StatusForbidden)
		return
	}
	proxy := &httputil.ReverseProxy{
		Transport:     g.transport,
		FlushInterval: -1,
		Rewrite: func(out *httputil.ProxyRequest) {
			out.Out.URL.Scheme = scheme
			out.Out.URL.Host = host
			out.Out.Host = host
			if verdict.address != "" {
				out.Out = out.Out.WithContext(context.WithValue(out.Out.Context(), pinnedAddress{}, verdict.address))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, "egress-guard: "+host+": "+err.Error(), http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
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

func (g *guard) intercept(client net.Conn, host string) {
	secured := tls.Server(client, &tls.Config{
		NextProtos: []string{"http/1.1"},
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return g.authority.leafFor(host)
		},
	})
	done := make(chan struct{})
	conn := &closeNotifyingConn{Conn: secured, closed: done}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			g.forward(w, r, "https", host)
		}),
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){},
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	server.Serve(&singleConnListener{conn: conn, done: done})
}

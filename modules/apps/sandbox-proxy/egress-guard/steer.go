package main

import (
	"bytes"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const helloTimeout = 10 * time.Second

var errHelloRead = errors.New("the client hello was read")

type listeners struct {
	dnsPackets net.PacketConn
	dnsStreams net.Listener
	plain      net.Listener
	secure     net.Listener
}

func listen(cfg config) (listeners, error) {
	var l listeners
	var err error
	if l.dnsPackets, err = net.ListenPacket("udp", cfg.DNSListen); err != nil {
		return l, err
	}
	if l.dnsStreams, err = net.Listen("tcp", cfg.DNSListen); err != nil {
		return l, err
	}
	if l.plain, err = net.Listen("tcp", cfg.HTTPListen); err != nil {
		return l, err
	}
	l.secure, err = net.Listen("tcp", cfg.TLSListen)
	return l, err
}

func (g *guard) serve(l listeners) error {
	plain := &http.Server{Handler: http.HandlerFunc(g.servePlain), ReadHeaderTimeout: 30 * time.Second}
	errs := make(chan error, 4)
	go func() { errs <- g.resolver.serveUDP(l.dnsPackets) }()
	go func() { errs <- g.resolver.serveTCP(l.dnsStreams) }()
	go func() { errs <- plain.Serve(l.plain) }()
	go func() { errs <- g.serveTLS(l.secure) }()
	return <-errs
}

func (g *guard) servePlain(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(hostOnly(r.Host))
	switch {
	case r.Method == http.MethodConnect:
		g.serveSSH(w, r)
	case host == "":
		http.Error(w, "egress-guard: the request names no host", http.StatusBadRequest)
	case host != g.address:
		g.forward(w, r, "http", host)
	case r.Method == http.MethodGet && r.URL.Path == refusalsPath:
		g.serveRefusals(w, r)
	default:
		http.NotFound(w, r)
	}
}

type replayConn struct {
	net.Conn
	reader io.Reader
}

func (c replayConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

type peekConn struct{ replayConn }

func (peekConn) Write(p []byte) (int, error) { return len(p), nil }
func (peekConn) Close() error                { return nil }

func readServerName(client net.Conn) (string, []byte, error) {
	var hello bytes.Buffer
	var name string
	client.SetReadDeadline(time.Now().Add(helloTimeout))
	defer client.SetReadDeadline(time.Time{})
	peek := peekConn{replayConn{Conn: client, reader: io.TeeReader(client, &hello)}}
	err := tls.Server(peek, &tls.Config{
		GetConfigForClient: func(info *tls.ClientHelloInfo) (*tls.Config, error) {
			name = strings.ToLower(info.ServerName)
			return nil, errHelloRead
		},
	}).Handshake()
	if !errors.Is(err, errHelloRead) {
		return "", nil, err
	}
	if name == "" {
		return "", nil, errors.New("the client hello names no server")
	}
	return name, hello.Bytes(), nil
}

func (g *guard) serveTLS(listener net.Listener) error {
	for {
		client, err := listener.Accept()
		if err != nil {
			return err
		}
		go g.steerTLS(client)
	}
}

func (g *guard) steerTLS(client net.Conn) {
	host, hello, err := readServerName(client)
	if err != nil {
		g.journal.record(entry{Action: "error", Rule: "server-name", Reason: err.Error()})
		client.Close()
		return
	}
	replayed := replayConn{Conn: client, reader: io.MultiReader(bytes.NewReader(hello), client)}
	if g.policy.hasFullAccess(host) {
		g.splice(replayed, host)
		return
	}
	g.intercept(replayed, host)
}

func (g *guard) splice(client net.Conn, host string) {
	upstream, err := g.dial("tcp", net.JoinHostPort(host, "443"))
	if err != nil {
		g.journal.record(entry{Action: "error", Rule: "full-access", Host: host, Reason: err.Error()})
		client.Close()
		return
	}
	g.journal.record(entry{Action: "tunnel", Rule: "full-access", Host: host})
	relay(client, upstream)
}

func relay(client, upstream net.Conn) {
	sent := make(chan struct{})
	go func() {
		io.Copy(upstream, client)
		if half, ok := upstream.(interface{ CloseWrite() error }); ok {
			half.CloseWrite()
		} else {
			upstream.Close()
		}
		close(sent)
	}()
	io.Copy(client, upstream)
	client.Close()
	upstream.Close()
	<-sent
}

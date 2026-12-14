package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const sshPort = "22"

func (p *policy) decideSSH(host, port string) verdict {
	if port != sshPort {
		return deny("ssh", "the guard relays ssh on only port 22, not "+port)
	}
	if matchesAny(p.sshAccess.names, host) {
		return allow("ssh")
	}
	if addr, ok := p.admits(p.sshAccess, host); ok {
		return verdict{allowed: true, rule: "ssh-range", address: addr.String()}
	}
	return deny("ssh", "ssh to "+host+" is not allowed")
}

func (p *policy) unblockSSH(host, port string) string {
	if port != sshPort {
		return "nothing allows it: ssh goes through the guard only to port 22"
	}
	if example := rangeExample(host); example != "" {
		return fmt.Sprintf("`sandbox-proxy allow ssh add %s` (or a range holding it, like %s) lets every guarded sandbox open ssh to it", host, example)
	}
	return fmt.Sprintf("`sandbox-proxy allow ssh add %s` lets every guarded sandbox open ssh to %s", host, host)
}

func (g *guard) serveSSH(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		http.Error(w, "egress-guard: CONNECT needs <host>:<port>", http.StatusBadRequest)
		return
	}
	host = strings.ToLower(host)
	verdict := g.policy.decideSSH(host, port)
	action := "tunnel"
	switch {
	case !verdict.allowed && g.logOnly:
		action = "would-deny"
	case !verdict.allowed:
		action = "deny"
	}
	g.journal.record(entry{Action: action, Rule: verdict.rule, Method: "SSH", Host: host, Reason: verdict.reason})
	if action == "deny" {
		unblock := g.policy.unblockSSH(host, port)
		g.ledger.note(hostOnly(r.RemoteAddr), refusal{Method: "SSH", Host: host, Rule: verdict.rule, Reason: verdict.reason, Unblock: unblock})
		http.Error(w, refusalBody(verdict.reason, unblock), http.StatusForbidden)
		return
	}
	upstream, err := g.dial("tcp", net.JoinHostPort(cmp.Or(verdict.address, host), port))
	if err != nil {
		http.Error(w, "egress-guard: "+host+": "+err.Error(), http.StatusBadGateway)
		return
	}
	client, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		upstream.Close()
		return
	}
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		client.Close()
		upstream.Close()
		return
	}
	relay(replayConn{Conn: client, reader: buffered}, upstream)
}

func connectThrough(guardURL, host, port string, stdin io.Reader, stdout io.Writer) error {
	guard, err := url.Parse(guardURL)
	if err != nil || guard.Host == "" {
		return errors.New("connect: SANDBOX_EGRESS_GUARD names no guard (this session is not behind egress-guard)")
	}
	address := guard.Host
	if guard.Port() == "" {
		address = net.JoinHostPort(guard.Hostname(), "80")
	}
	conn, err := net.DialTimeout("tcp", address, 30*time.Second)
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()
	target := net.JoinHostPort(host, port)
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
	if err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return fmt.Errorf("connect to %s: %s", target, strings.TrimSpace(string(body)))
	}
	go func() {
		io.Copy(conn, stdin)
		if tcp, ok := conn.(*net.TCPConn); ok {
			tcp.CloseWrite()
		}
	}()
	_, err = io.Copy(stdout, reader)
	return err
}

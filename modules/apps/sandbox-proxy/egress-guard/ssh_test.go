package main

import (
	"bytes"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
)

type sshServer struct {
	listener net.Listener
	mu       sync.Mutex
	asked    []string
}

func newSSHServer(t *testing.T) *sshServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				io.WriteString(conn, "SSH-2.0-test\r\n")
				io.Copy(conn, conn)
			}()
		}
	}()
	return &sshServer{listener: listener}
}

func (s *sshServer) dialsAsked() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.asked...)
}

func startSSHGuard(t *testing.T, logOnly bool, cfg config) (running, *sshServer) {
	t.Helper()
	server := newSSHServer(t)
	guarded := startGuardIn(t, logOnly, cfg, newUpstream(t, false))
	guarded.guard.dial = func(network, address string) (net.Conn, error) {
		server.mu.Lock()
		server.asked = append(server.asked, address)
		server.mu.Unlock()
		return net.Dial(network, server.listener.Addr().String())
	}
	return guarded, server
}

func connectFor(t *testing.T, guarded running, host, port string) (string, error) {
	t.Helper()
	var stdout bytes.Buffer
	err := connectThrough(guarded.url(), host, port, strings.NewReader("client hello\n"), &stdout)
	return stdout.String(), err
}

func TestSSHToAnAllowedHostIsRelayed(t *testing.T) {
	guarded, server := startSSHGuard(t, false, config{SSHAccess: []string{"*.timeplay.me"}})

	out, err := connectFor(t, guarded, "carnival-prod.timeplay.me", "22")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if out != "SSH-2.0-test\r\nclient hello\n" {
		t.Fatalf("the relayed stream: %q", out)
	}
	if asked := server.dialsAsked(); len(asked) != 1 || asked[0] != "carnival-prod.timeplay.me:22" {
		t.Fatalf("the guard dialed %v", asked)
	}
	entries := guarded.journal.entries(t)
	if len(entries) != 1 || entries[0].Action != "tunnel" || entries[0].Rule != "ssh" || entries[0].Host != "carnival-prod.timeplay.me" {
		t.Fatalf("log: %+v", entries)
	}
}

func TestSSHOutsideTheAllowedHostsIsRefused(t *testing.T) {
	guarded, server := startSSHGuard(t, false, config{SSHAccess: []string{"*.timeplay.me"}, FullAccess: []string{"example.com"}})

	for _, target := range []struct{ host, port, unblock string }{
		{"example.com", "22", "sandbox-proxy allow ssh add example.com"},
		{"carnival-prod.timeplay.me", "2222", "only port 22"},
		{"10.20.51.13", "22", "sandbox-proxy allow ssh add 10.20.51.13"},
	} {
		_, err := connectFor(t, guarded, target.host, target.port)
		if err == nil || !strings.Contains(err.Error(), target.unblock) {
			t.Fatalf("ssh to %s:%s: %v", target.host, target.port, err)
		}
	}
	if asked := server.dialsAsked(); len(asked) != 0 {
		t.Fatalf("a refused connection was dialed: %v", asked)
	}
	refused := guarded.guard.ledger.drain("127.0.0.1")
	if len(refused) != 3 || refused[0].Method != "SSH" || !strings.Contains(refused[0].Unblock, "sandbox-proxy allow ssh add example.com") {
		t.Fatalf("refusals handed to the session: %+v", refused)
	}
}

func TestLogOnlyRelaysSSHItWouldRefuse(t *testing.T) {
	guarded, server := startSSHGuard(t, true, config{})

	if _, err := connectFor(t, guarded, "carnival-prod.timeplay.me", "22"); err != nil {
		t.Fatalf("connect: %v", err)
	}
	if asked := server.dialsAsked(); len(asked) != 1 {
		t.Fatalf("the guard dialed %v", asked)
	}
	entries := guarded.journal.entries(t)
	if len(entries) != 1 || entries[0].Action != "would-deny" || entries[0].Rule != "ssh" {
		t.Fatalf("log: %+v", entries)
	}
}

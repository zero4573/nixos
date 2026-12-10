package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

var defaultHosts = []string{
	"github.com", "ssh.github.com",
	"bitbucket.org", "ssh.bitbucket.org", "altssh.bitbucket.org",
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func serveMain(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	gitSock := fs.String("git-socket", "", "unix socket for git's transport (GIT_SSH_BROKER_SOCKET)")
	agentSock := fs.String("agent-socket", "", "unix socket of the filtering agent (SSH_AUTH_SOCK in the sandbox)")
	upstream := fs.String("upstream-agent", os.Getenv("SSH_AUTH_SOCK"), "the host's ssh-agent socket")
	sshBin := fs.String("ssh", "ssh", "the host's ssh command")
	var hosts, signingKeys, loginKeys, rewritable, emails, pushOwners listFlag
	fs.Var(&hosts, "allow-host", "an allowed remote host (repeatable; default GitHub and Bitbucket)")
	fs.Var(&signingKeys, "signing-key", "an OpenSSH public key the agent may sign git signatures with (repeatable)")
	fs.Var(&loginKeys, "login-key", "an OpenSSH public key the agent may sign anything with, SSH logins included (repeatable)")
	fs.Var(&rewritable, "rewritable-branch", "a branch glob (path.Match: * doesn't cross /) a push may rewrite when it drops only your commits (repeatable; default none)")
	fs.Var(&emails, "identity-email", "one of your git emails: the commits a rewrite may drop (repeatable; none: no rewrite)")
	fs.Var(&pushOwners, "push-owner", "where a push may go: git@<host>:<owner> or git@<host>:<owner>/<repo> (repeatable; none: no push)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *gitSock == "" {
		fmt.Fprintln(os.Stderr, "git-ssh-broker serve: --git-socket is required")
		return 2
	}
	rewrite, err := newRewritePolicy(rewritable, emails)
	if err != nil {
		fmt.Fprintf(os.Stderr, "git-ssh-broker serve: %v\n", err)
		return 2
	}
	push, err := newPushPolicy(pushOwners)
	if err != nil {
		fmt.Fprintf(os.Stderr, "git-ssh-broker serve: %v\n", err)
		return 2
	}
	logger := log.New(os.Stderr, "git-ssh-broker: ", 0)
	if len(hosts) == 0 {
		hosts = defaultHosts
	}
	t := &transport{hosts: map[string]bool{}, sshCmd: []string{*sshBin}, rewrite: rewrite, push: push, logf: logger.Printf}
	for _, h := range hosts {
		t.hosts[strings.ToLower(h)] = true
	}

	var listeners []net.Listener
	listen := func(path string) (net.Listener, error) {
		os.Remove(path)
		l, err := net.Listen("unix", path)
		if err == nil {
			os.Chmod(path, 0o600)
			listeners = append(listeners, l)
		}
		return l, err
	}
	gl, err := listen(*gitSock)
	if err != nil {
		logger.Print(err)
		return 1
	}
	go t.serve(gl)

	if *agentSock != "" {
		switch {
		case len(signingKeys) == 0 && len(loginKeys) == 0:
			logger.Print("no --signing-key or --login-key: the agent is off")
		case *upstream == "":
			logger.Print("no upstream agent (--upstream-agent or SSH_AUTH_SOCK): the agent is off")
		default:
			keys, err := loadPublicKeys(signingKeys)
			if err != nil {
				logger.Print(err)
				return 1
			}
			logins, err := loadPublicKeys(loginKeys)
			if err != nil {
				logger.Print(err)
				return 1
			}
			al, err := listen(*agentSock)
			if err != nil {
				logger.Print(err)
				return 1
			}
			a := &signingAgent{upstream: *upstream, keys: keys, loginKeys: logins, logf: logger.Printf}
			go a.serve(al)
		}
	}

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	<-sig
	for _, l := range listeners {
		l.Close() // removes the socket file
	}
	return 0
}

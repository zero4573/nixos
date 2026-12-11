package main

import (
	"fmt"
	"io"
	"log"
	"net"
	"strconv"
	"time"
)

type portRelay struct {
	listener net.Listener
	target   string
}

func listenRelays(listenHost, targetHost string, ports []string) ([]portRelay, error) {
	if targetHost == "" || len(ports) == 0 {
		return nil, fmt.Errorf("relay needs a target host and at least one port")
	}
	relays := make([]portRelay, 0, len(ports))
	for _, port := range ports {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			closeRelays(relays)
			return nil, fmt.Errorf("relay port %q is not a port number", port)
		}
		listener, err := net.Listen("tcp", net.JoinHostPort(listenHost, port))
		if err != nil {
			closeRelays(relays)
			return nil, err
		}
		relays = append(relays, portRelay{listener: listener, target: net.JoinHostPort(targetHost, port)})
	}
	return relays, nil
}

func closeRelays(relays []portRelay) {
	for _, relay := range relays {
		relay.listener.Close()
	}
}

func (r portRelay) serve() error {
	for {
		incoming, err := r.listener.Accept()
		if err != nil {
			return err
		}
		go r.forward(incoming)
	}
}

func (r portRelay) forward(incoming net.Conn) {
	defer incoming.Close()
	outgoing, err := net.DialTimeout("tcp", r.target, 10*time.Second)
	if err != nil {
		log.Printf("relay to %s: %v", r.target, err)
		return
	}
	defer outgoing.Close()
	done := make(chan struct{}, 2)
	pipe := func(to, from net.Conn) {
		io.Copy(to, from)
		if half, ok := to.(*net.TCPConn); ok {
			half.CloseWrite()
		}
		done <- struct{}{}
	}
	go pipe(outgoing, incoming)
	go pipe(incoming, outgoing)
	<-done
	<-done
}

func runRelays(targetHost string, ports []string) error {
	relays, err := listenRelays("", targetHost, ports)
	if err != nil {
		return err
	}
	failed := make(chan error, len(relays))
	for _, relay := range relays {
		log.Printf("relaying %s to %s", relay.listener.Addr(), relay.target)
		go func() { failed <- relay.serve() }()
	}
	return <-failed
}

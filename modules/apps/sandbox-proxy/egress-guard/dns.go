package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

const (
	dnsHeaderBytes  = 12
	dnsMaxLabel     = 63
	dnsTypeA        = 1
	dnsClassIN      = 1
	dnsRcodeFormErr = 1
	dnsRcodeNotImp  = 4
	dnsAnswerTTL    = 300
	dnsStreamIdle   = 10 * time.Second
)

type resolver struct {
	address net.IP
	names   map[string]net.IP
}

func newResolver(address string, names map[string]string) (*resolver, error) {
	r := &resolver{address: net.ParseIP(address).To4(), names: map[string]net.IP{}}
	if r.address == nil {
		return nil, fmt.Errorf("address %q is not the guard's IPv4 address", address)
	}
	for name, ip := range names {
		parsed := net.ParseIP(ip).To4()
		if parsed == nil {
			return nil, fmt.Errorf("localNames: %s maps to %q, not an IPv4 address", name, ip)
		}
		r.names[strings.ToLower(name)] = parsed
	}
	return r, nil
}

func (r *resolver) addressOf(name string) net.IP {
	if ip, local := r.names[name]; local {
		return ip
	}
	return r.address
}

func readQuestion(msg []byte) (name string, end int, ok bool) {
	var labels []string
	at := dnsHeaderBytes
	for {
		if at >= len(msg) {
			return "", 0, false
		}
		size := int(msg[at])
		at++
		if size == 0 {
			break
		}
		if size > dnsMaxLabel || at+size > len(msg) {
			return "", 0, false
		}
		labels = append(labels, string(msg[at:at+size]))
		at += size
	}
	if at+4 > len(msg) {
		return "", 0, false
	}
	return strings.ToLower(strings.Join(labels, ".")), at + 4, true
}

func (r *resolver) answer(query []byte) []byte {
	if len(query) < dnsHeaderBytes || query[2]&0x80 != 0 {
		return nil
	}
	if opcode := query[2] >> 3 & 0x0f; opcode != 0 {
		return dnsReply(query, nil, dnsRcodeNotImp, nil)
	}
	name, end, ok := readQuestion(query)
	if !ok || binary.BigEndian.Uint16(query[4:6]) != 1 {
		return dnsReply(query, nil, dnsRcodeFormErr, nil)
	}
	question := query[dnsHeaderBytes:end]
	qtype := binary.BigEndian.Uint16(question[len(question)-4:])
	qclass := binary.BigEndian.Uint16(question[len(question)-2:])
	if qtype != dnsTypeA || qclass != dnsClassIN {
		return dnsReply(query, question, 0, nil)
	}
	return dnsReply(query, question, 0, r.addressOf(name))
}

func dnsReply(query, question []byte, rcode byte, address net.IP) []byte {
	out := make([]byte, dnsHeaderBytes, dnsHeaderBytes+len(question)+16)
	copy(out, query[:2])
	out[2] = 0x80 | 0x04 | query[2]&0x79
	out[3] = 0x80 | rcode
	if question != nil {
		out[5] = 1
		out = append(out, question...)
	}
	if address != nil {
		out[7] = 1
		out = append(out, 0xc0, dnsHeaderBytes, 0, dnsTypeA, 0, dnsClassIN)
		out = binary.BigEndian.AppendUint32(out, dnsAnswerTTL)
		out = append(out, 0, net.IPv4len)
		out = append(out, address...)
	}
	return out
}

func (r *resolver) serveUDP(conn net.PacketConn) error {
	buf := make([]byte, 4096)
	for {
		n, from, err := conn.ReadFrom(buf)
		if err != nil {
			return err
		}
		if reply := r.answer(buf[:n]); reply != nil {
			conn.WriteTo(reply, from)
		}
	}
}

func (r *resolver) serveTCP(listener net.Listener) error {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return err
		}
		go r.serveStream(conn)
	}
}

func (r *resolver) serveStream(conn net.Conn) {
	defer conn.Close()
	for {
		conn.SetDeadline(time.Now().Add(dnsStreamIdle))
		var size [2]byte
		if _, err := io.ReadFull(conn, size[:]); err != nil {
			return
		}
		query := make([]byte, binary.BigEndian.Uint16(size[:]))
		if _, err := io.ReadFull(conn, query); err != nil {
			return
		}
		reply := r.answer(query)
		if reply == nil {
			return
		}
		if _, err := conn.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(reply))), reply...)); err != nil {
			return
		}
	}
}

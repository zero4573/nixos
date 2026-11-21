package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
)

// https://datatracker.ietf.org/doc/html/draft-miller-ssh-agent message numbers
const (
	agentFailure          = 5
	agentRequestIdentites = 11
	agentIdentitiesAnswer = 12
	agentSignRequest      = 13
)

const sshsigMagic = "SSHSIG"

type signingAgent struct {
	upstream  string
	keys      map[string]bool
	loginKeys map[string]bool
	logf      func(format string, args ...any)
}

func loadPublicKeys(paths []string) (map[string]bool, error) {
	keys := map[string]bool{}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		f := strings.Fields(string(data))
		if len(f) < 2 {
			return nil, fmt.Errorf("%s: not an OpenSSH public key", p)
		}
		blob, err := base64.StdEncoding.DecodeString(f[1])
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		keys[string(blob)] = true
	}
	return keys, nil
}

func (a *signingAgent) serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			return err
		}
		go a.handle(c)
	}
}

func (a *signingAgent) handle(c net.Conn) {
	defer c.Close()
	for {
		msg, err := readAgentMsg(c)
		if err != nil {
			return
		}
		reply := a.answer(msg)
		if err := writeAgentMsg(c, reply); err != nil {
			return
		}
	}
}

func (a *signingAgent) answer(msg []byte) []byte {
	failure := []byte{agentFailure}
	if len(msg) == 0 {
		return failure
	}
	switch msg[0] {
	case agentRequestIdentites:
		reply, err := a.upstreamCall(msg)
		if err != nil {
			a.logf("agent: listing keys: %v", err)
			return failure
		}
		filtered, err := a.filterIdentities(reply)
		if err != nil {
			a.logf("agent: %v", err)
			return failure
		}
		return filtered
	case agentSignRequest:
		kind, err := a.allowSign(msg[1:])
		if err != nil {
			a.logf("agent: refused a signature: %v", err)
			return failure
		}
		reply, err := a.upstreamCall(msg)
		if err != nil {
			a.logf("agent: signing: %v", err)
			return failure
		}
		a.logf("agent: signed %s", kind)
		return reply
	default:
		return failure
	}
}

func (a *signingAgent) allowSign(p []byte) (string, error) {
	key, rest, err := readString(p)
	if err != nil {
		return "", err
	}
	if a.loginKeys[string(key)] {
		return "with a login key", nil
	}
	if !a.keys[string(key)] {
		return "", errors.New("not a signing or login key")
	}
	data, _, err := readString(rest)
	if err != nil {
		return "", err
	}
	if !bytes.HasPrefix(data, []byte(sshsigMagic)) {
		return "", errors.New("not an SSHSIG signature (an SSH login?)")
	}
	ns, _, err := readString(data[len(sshsigMagic):])
	if err != nil {
		return "", err
	}
	if string(ns) != "git" {
		return "", fmt.Errorf("namespace %q, only git signatures are allowed", ns)
	}
	return "a git signature", nil
}

func (a *signingAgent) filterIdentities(reply []byte) ([]byte, error) {
	if len(reply) < 5 || reply[0] != agentIdentitiesAnswer {
		return nil, errors.New("unexpected identities answer from the upstream agent")
	}
	n := binary.BigEndian.Uint32(reply[1:5])
	rest := reply[5:]
	var out bytes.Buffer
	kept := uint32(0)
	for i := uint32(0); i < n; i++ {
		key, r, err := readString(rest)
		if err != nil {
			return nil, err
		}
		comment, r, err := readString(r)
		if err != nil {
			return nil, err
		}
		rest = r
		if a.keys[string(key)] || a.loginKeys[string(key)] {
			writeString(&out, key)
			writeString(&out, comment)
			kept++
		}
	}
	res := []byte{agentIdentitiesAnswer, 0, 0, 0, 0}
	binary.BigEndian.PutUint32(res[1:], kept)
	return append(res, out.Bytes()...), nil
}

func (a *signingAgent) upstreamCall(msg []byte) ([]byte, error) {
	c, err := net.Dial("unix", a.upstream)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if err := writeAgentMsg(c, msg); err != nil {
		return nil, err
	}
	return readAgentMsg(c)
}

func readAgentMsg(r io.Reader) ([]byte, error) {
	var l [4]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(l[:])
	if n > 256*1024 {
		return nil, fmt.Errorf("agent message too long (%d bytes)", n)
	}
	msg := make([]byte, n)
	_, err := io.ReadFull(r, msg)
	return msg, err
}

func writeAgentMsg(w io.Writer, msg []byte) error {
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(msg)))
	_, err := w.Write(append(l[:], msg...))
	return err
}

func readString(p []byte) (s, rest []byte, err error) {
	if len(p) < 4 {
		return nil, nil, errors.New("truncated message")
	}
	n := binary.BigEndian.Uint32(p)
	if uint64(len(p)-4) < uint64(n) {
		return nil, nil, errors.New("truncated message")
	}
	return p[4 : 4+n], p[4+n:], nil
}

func writeString(b *bytes.Buffer, s []byte) {
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(s)))
	b.Write(l[:])
	b.Write(s)
}

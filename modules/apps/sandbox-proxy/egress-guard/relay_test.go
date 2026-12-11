package main

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestARelayedPortReachesTheSamePortOfTheTarget(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Write(append([]byte("got "), body...))
	}))
	defer site.Close()
	_, port, _ := net.SplitHostPort(site.Listener.Addr().String())

	relays, err := listenRelays("127.0.0.2", "127.0.0.1", []string{port})
	if err != nil {
		t.Fatal(err)
	}
	defer closeRelays(relays)
	go relays[0].serve()

	resp, err := http.Post("http://"+relays[0].listener.Addr().String()+"/", "text/plain", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "got hello" {
		t.Fatalf("through the relay: %q", body)
	}
}

func TestRelayArgumentsAreChecked(t *testing.T) {
	for _, ports := range [][]string{{}, {"http"}, {"0"}, {"70000"}} {
		if relays, err := listenRelays("127.0.0.1", "target", ports); err == nil {
			closeRelays(relays)
			t.Errorf("ports %v were accepted", ports)
		}
	}
	if _, err := listenRelays("127.0.0.1", "", []string{"8080"}); err == nil {
		t.Error("an empty target was accepted")
	}
}

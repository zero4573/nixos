package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func pendingRefusals(t *testing.T, guarded running) []refusal {
	t.Helper()
	pending, err := fetchRefusals(directClient(), guarded.proxy.String())
	if err != nil {
		t.Fatal(err)
	}
	return pending
}

func TestARefusalIsReportedOnceToTheSessionThatMadeIt(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{}, site)
	target := "https://" + site.hostport() + "/v1/events"

	for range 3 {
		status, body := send(t, guarded.client(), "POST", target, "application/json", "{}")
		if status != http.StatusForbidden || !strings.Contains(body, "stop and ask the user") {
			t.Fatalf("POST through the guard: %d %q", status, body)
		}
	}
	send(t, guarded.client(), "GET", target, "", "")

	pending := pendingRefusals(t, guarded)
	if len(pending) != 1 {
		t.Fatalf("pending refusals: %+v, want the one POST", pending)
	}
	got := pending[0]
	if got.Method != "POST" || got.Host != "127.0.0.1" || got.Rule != "method" || got.Count != 3 {
		t.Errorf("the refusal is %+v", got)
	}
	if !strings.Contains(got.Unblock, "sandbox-proxy egress-allow add 127.0.0.1") || strings.Contains(got.Unblock, "push-owner") {
		t.Errorf("the refusal's unblock is %q", got.Unblock)
	}
	if again := pendingRefusals(t, guarded); len(again) != 0 {
		t.Errorf("a reported refusal is reported again: %+v", again)
	}
}

func TestALedgerKeepsEachSessionsRefusalsApart(t *testing.T) {
	l := newLedger()
	l.note("172.30.97.10", refusal{Method: "POST", Host: "a.example.org", Rule: "method"})
	l.note("172.30.97.10", refusal{Method: "POST", Host: "a.example.org", Rule: "method"})
	l.note("172.30.97.11", refusal{Method: "PUT", Host: "b.example.org", Rule: "method"})

	if other := l.drain("172.30.97.12"); len(other) != 0 {
		t.Errorf("a session with no refusal was handed %+v", other)
	}
	first := l.drain("172.30.97.10")
	if len(first) != 1 || first[0].Host != "a.example.org" || first[0].Count != 2 {
		t.Errorf("the first session was handed %+v", first)
	}
	second := l.drain("172.30.97.11")
	if len(second) != 1 || second[0].Host != "b.example.org" || second[0].Count != 1 {
		t.Errorf("the second session was handed %+v", second)
	}

	for i := range maxRefusalsPerClient + 5 {
		l.note("172.30.97.10", refusal{Method: "POST", Host: strings.Repeat("x", i+1) + ".example.org", Rule: "method"})
	}
	if kept := l.drain("172.30.97.10"); len(kept) != maxRefusalsPerClient {
		t.Errorf("a session's ledger holds %d refusals, want at most %d", len(kept), maxRefusalsPerClient)
	}
}

func TestAQuietHostIsRefusedButNotReported(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{QuietHosts: []string{"127.0.0.1"}}, site)

	if status, _ := send(t, guarded.client(), "POST", "https://"+site.hostport()+"/telemetry", "application/json", "{}"); status != http.StatusForbidden {
		t.Fatalf("POST to a quiet host: %d, want 403", status)
	}
	if pending := pendingRefusals(t, guarded); len(pending) != 0 {
		t.Errorf("a quiet host's refusal is reported: %+v", pending)
	}
	if len(site.requests()) != 0 {
		t.Errorf("a quiet host received %+v", site.requests())
	}
}

func TestLogOnlyReportsNothing(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuardIn(t, true, config{}, site)

	send(t, guarded.client(), "POST", "https://"+site.hostport()+"/v1/events", "application/json", "{}")
	if pending := pendingRefusals(t, guarded); len(pending) != 0 {
		t.Errorf("the log-only port reports %+v", pending)
	}
}

func TestAForgeRefusalNamesThePushOwner(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{GitFetchHosts: []string{"127.0.0.1"}}, site)

	_, body := send(t, guarded.client(), "POST", "https://"+site.hostport()+"/someone/project/issues", "application/json", "{}")
	for _, want := range []string{"sandbox-proxy push-owner add git@127.0.0.1:<owner>", "sandbox-proxy egress-allow add 127.0.0.1"} {
		if !strings.Contains(body, want) {
			t.Errorf("a forge refusal lacks %q: %q", want, body)
		}
	}
}

func runHook(t *testing.T, guarded running, mode, event string) string {
	t.Helper()
	env := map[string]string{"SANDBOX_EGRESS": mode, "HTTPS_PROXY": guarded.proxy.String()}
	var out bytes.Buffer
	stdin := strings.NewReader(`{"hook_event_name":"` + event + `","tool_name":"Bash"}`)
	if err := runClaudeHook(stdin, &out, func(name string) string { return env[name] }, directClient()); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestTheClaudeHookTellsTheAgentWhatWasRefused(t *testing.T) {
	site := newUpstream(t, true)
	guarded := startGuard(t, config{}, site)
	refuseOne := func() {
		send(t, guarded.client(), "POST", "https://"+site.hostport()+"/v1/events", "application/json", "{}")
	}

	if out := runHook(t, guarded, "enforce", "PostToolUse"); out != "" {
		t.Errorf("the hook spoke with nothing refused: %q", out)
	}

	refuseOne()
	if out := runHook(t, guarded, "log", "PostToolUse"); out != "" {
		t.Errorf("the hook spoke in a session that is not enforced: %q", out)
	}

	var said hookOutput
	if err := json.Unmarshal([]byte(runHook(t, guarded, "enforce", "PostToolUseFailure")), &said); err != nil {
		t.Fatal(err)
	}
	if said.Specific.Event != "PostToolUseFailure" {
		t.Errorf("the hook answers for the event %q", said.Specific.Event)
	}
	for _, want := range []string{"refused 1 request(s)", "POST to 127.0.0.1", "sandbox-proxy egress-allow add 127.0.0.1", "stop and ask the user"} {
		if !strings.Contains(said.Specific.AdditionalContext, want) {
			t.Errorf("the hook's context lacks %q: %q", want, said.Specific.AdditionalContext)
		}
	}
	if out := runHook(t, guarded, "enforce", "PostToolUse"); out != "" {
		t.Errorf("the hook repeats a reported refusal: %q", out)
	}
}

func TestAnUnreachableGuardDoesNotBreakTheHook(t *testing.T) {
	env := map[string]string{"SANDBOX_EGRESS": "enforce", "HTTPS_PROXY": "http://127.0.0.1:1"}
	var out bytes.Buffer
	err := runClaudeHook(strings.NewReader(`{"hook_event_name":"PostToolUse"}`), &out, func(name string) string { return env[name] }, directClient())
	if err == nil || out.Len() != 0 {
		t.Errorf("an unreachable guard: err %v, output %q", err, out.String())
	}
}

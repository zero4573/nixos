package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type refusal struct {
	Method  string `json:"method"`
	Host    string `json:"host"`
	Rule    string `json:"rule"`
	Reason  string `json:"reason"`
	Unblock string `json:"unblock"`
	Count   int    `json:"count"`
}

func (r refusal) sameRequestAs(other refusal) bool {
	return r.Method == other.Method && r.Host == other.Host && r.Rule == other.Rule
}

const (
	maxLedgerClients     = 512
	maxRefusalsPerClient = 50
	refusalsPath         = "/refusals"
)

type ledger struct {
	mu       sync.Mutex
	byClient map[string][]refusal
}

func newLedger() *ledger { return &ledger{byClient: map[string][]refusal{}} }

func (l *ledger) note(client string, noted refusal) {
	l.mu.Lock()
	defer l.mu.Unlock()
	pending, known := l.byClient[client]
	for i := range pending {
		if pending[i].sameRequestAs(noted) {
			pending[i].Count++
			return
		}
	}
	if (!known && len(l.byClient) >= maxLedgerClients) || len(pending) >= maxRefusalsPerClient {
		return
	}
	noted.Count = 1
	l.byClient[client] = append(pending, noted)
}

func (l *ledger) drain(client string) []refusal {
	l.mu.Lock()
	defer l.mu.Unlock()
	pending := l.byClient[client]
	delete(l.byClient, client)
	return pending
}

func (g *guard) serveRefusals(w http.ResponseWriter, r *http.Request) {
	pending := g.ledger.drain(hostOnly(r.RemoteAddr))
	if pending == nil {
		pending = []refusal{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(pending)
}

func refusalBody(reason, unblock string) string {
	return "egress-guard: " + reason + ". " + refusalAdvice(unblock)
}

func refusalAdvice(unblock string) string {
	return "Only the user can allow it, on the host: " + unblock + ". It applies at once, with no restart. Do not retry it or look for another route: if the task needs it, stop and ask the user."
}

func refusalNotice(pending []refusal) string {
	var notice strings.Builder
	total := 0
	for _, r := range pending {
		total += r.Count
	}
	fmt.Fprintf(&notice, "egress-guard refused %d request(s) this session made since its last report. They never reached the site, whatever the tool printed:\n", total)
	for _, r := range pending {
		fmt.Fprintf(&notice, "- %s (%d time(s)). %s\n", r.Reason, r.Count, refusalAdvice(r.Unblock))
	}
	return notice.String()
}

type hookInput struct {
	Event string `json:"hook_event_name"`
}

type hookOutput struct {
	Specific hookSpecificOutput `json:"hookSpecificOutput"`
}

type hookSpecificOutput struct {
	Event             string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

func fetchRefusals(client *http.Client, guardURL string) ([]refusal, error) {
	response, err := client.Get(strings.TrimRight(guardURL, "/") + refusalsPath)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s%s: %s", guardURL, refusalsPath, response.Status)
	}
	var pending []refusal
	if err := json.NewDecoder(response.Body).Decode(&pending); err != nil {
		return nil, err
	}
	return pending, nil
}

func runClaudeHook(stdin io.Reader, stdout io.Writer, getenv func(string) string, client *http.Client) error {
	guardURL := getenv("SANDBOX_EGRESS_GUARD")
	if getenv("SANDBOX_EGRESS") != "enforce" || guardURL == "" {
		return nil
	}
	var input hookInput
	if err := json.NewDecoder(stdin).Decode(&input); err != nil {
		return fmt.Errorf("the hook input: %w", err)
	}
	pending, err := fetchRefusals(client, guardURL)
	if err != nil || len(pending) == 0 {
		return err
	}
	return json.NewEncoder(stdout).Encode(hookOutput{Specific: hookSpecificOutput{
		Event:             input.Event,
		AdditionalContext: refusalNotice(pending),
	}})
}

func directClient() *http.Client {
	return &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{Proxy: nil}}
}

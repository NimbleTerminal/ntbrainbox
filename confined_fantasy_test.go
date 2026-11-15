// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntconfine"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// buildFantasyWorker compiles the real worker binary from its own module.
func buildFantasyWorker(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "ntbrainbox-fantasy-worker")
	cmd := exec.Command("go", "build", "-o", out, "./cmd/ntbrainbox-fantasy-worker")
	cmd.Dir = filepath.Join("pkg", "brainbox", "drivers", "fantasy")
	cmd.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("cannot build the fantasy worker here: %v\n%s", err, msg)
	}
	if real, err := filepath.EvalSymlinks(out); err == nil {
		out = real
	}
	return out
}

// fakeModelAPI is an OpenAI-compatible chat completions endpoint that plays
// back scripted streaming responses and records what it was sent. It stands
// in for a real model provider on the far side of the host's proxy.
type fakeModelAPI struct {
	mu       sync.Mutex
	script   []string // one SSE body per request, in order
	requests []fakeRequest
}

type fakeRequest struct {
	Path string
	Auth string
	Body string
}

func chunk(delta, finish string) string {
	if finish == "" {
		finish = "null"
	} else {
		finish = `"` + finish + `"`
	}
	return `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"test-model","choices":[{"index":0,"delta":` +
		delta + `,"finish_reason":` + finish + `}]}` + "\n\n"
}

const sseDone = `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"test-model","choices":[],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}` +
	"\n\ndata: [DONE]\n\n"

func sayStream(parts ...string) string {
	var b strings.Builder
	for i, p := range parts {
		role := ""
		if i == 0 {
			role = `"role":"assistant",`
		}
		q, _ := json.Marshal(p)
		b.WriteString(chunk(`{`+role+`"content":`+string(q)+`}`, ""))
	}
	b.WriteString(chunk(`{}`, "stop"))
	b.WriteString(sseDone)
	return b.String()
}

func toolCallStream(id, name, args string) string {
	q, _ := json.Marshal(args)
	return chunk(`{"role":"assistant","tool_calls":[{"index":0,"id":"`+id+`","type":"function","function":{"name":"`+name+`","arguments":`+string(q)+`}}]}`, "") +
		chunk(`{}`, "tool_calls") + sseDone
}

func (f *fakeModelAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.requests = append(f.requests, fakeRequest{Path: r.URL.Path, Auth: r.Header.Get("Authorization"), Body: string(body)})
	var reply string
	if len(f.script) > 0 {
		reply, f.script = f.script[0], f.script[1:]
	} else {
		reply = sayStream("(script exhausted)")
	}
	f.mu.Unlock()
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	for _, event := range strings.SplitAfter(reply, "\n\n") {
		fmt.Fprint(w, event)
		if fl != nil {
			fl.Flush()
		}
	}
}

func (f *fakeModelAPI) seen() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.requests...)
}

// A real agent loop, in a real sandbox, reaching a model API only through
// the host's proxy: the Fantasy worker binary is confined, the fake model
// API is "the internet", and the API key exists only on the host.
func TestConfinedFantasyAgentEndToEnd(t *testing.T) {
	sup := ntconfine.Probe()
	if !sup.Available || !sup.ProxySocket {
		t.Skipf("this system cannot confine a worker to a proxy socket (%s)", sup.Detail)
	}
	workerBin := buildFantasyWorker(t)

	api := &fakeModelAPI{script: []string{
		toolCallStream("call_1", "chart__zoom", `{"from":"14:30","to":"14:35"}`),
		sayStream("Zoomed ", "to 14:30."),
	}}
	upstream := httptest.NewServer(api)
	defer upstream.Close()
	proxy, err := ServeProxy(map[string]Upstream{
		"models": {URL: upstream.URL + "/v1", Headers: map[string]string{"Authorization": "Bearer HOST-KEY"}},
	})
	must(t, err)
	defer proxy.Close()

	var zoomed []string
	var mu sync.Mutex
	tools := brainbox.NewHostTools()
	must(t, tools.Register(wire.ToolSpec{Name: "chart.zoom", Title: "Zoom chart", Description: "Zoom the chart to a time range.",
		InputSchema: json.RawMessage(`{"type":"object","required":["from","to"],"properties":{"from":{"type":"string"},"to":{"type":"string"}}}`)},
		func(_ context.Context, args json.RawMessage) (any, error) {
			mu.Lock()
			zoomed = append(zoomed, string(args))
			mu.Unlock()
			return "zoomed", nil
		}))

	exe, _ := os.Executable()
	var audit strings.Builder
	var auditMu sync.Mutex
	log := brainbox.NewAuditLog(lockedWriter{&auditMu, &audit}, brainbox.AuditOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher: Confined(BoxOptions{
			WorkerPath:  workerBin,
			WorkerArgs:  []string{"-model", "test-model", "-proxy-socket", proxy.Path()},
			StagePath:   exe,
			ProxySocket: proxy.Path(),
		}),
		Tools:        tools,
		SystemPrompt: "You are a chart companion.",
		Observer:     log,
		Budget:       brainbox.Budget{MaxToolCallsPerTurn: 5, MaxTurnTime: 20 * time.Second},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer s.Close()
	if r := s.Ready(); r.Harness != "fantasy" || !strings.HasSuffix(r.Model, "test-model") {
		t.Errorf("ready = %+v", r)
	}

	if _, err := s.Prompt(context.Background(), brainbox.Prompt{Text: "Zoom in on the spike."}); err != nil {
		t.Fatal(err)
	}
	var seq []string
	var text strings.Builder
	var done *wire.TurnComplete
	timeout := time.After(30 * time.Second)
	for done == nil {
		select {
		case f, ok := <-s.Events():
			if !ok {
				t.Fatalf("events closed; saw %v", seq)
			}
			switch f := f.(type) {
			case *wire.TextDelta:
				text.WriteString(f.Text)
			case *wire.Tool:
				seq = append(seq, f.Phase+" "+f.Name)
			case *wire.ApprovalRequest:
				seq = append(seq, "approval "+f.Tool)
				must(t, s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}))
			case *wire.Error:
				t.Errorf("error frame: %+v", f)
			case *brainbox.Exit:
				t.Fatalf("worker exited: %+v; saw %v", f, seq)
			case *wire.TurnComplete:
				done = f
			}
		case <-timeout:
			t.Fatalf("timed out; saw %v", seq)
		}
	}

	if done.Status != wire.StatusSuccess || done.Text != "Zoomed to 14:30." || text.String() != "Zoomed to 14:30." {
		t.Errorf("turn = %+v, streamed %q", done, text.String())
	}
	if got := strings.Join(seq, ", "); got != "started chart.zoom, approval chart.zoom, completed chart.zoom" {
		t.Errorf("sequence = %s", got)
	}
	mu.Lock()
	if len(zoomed) != 1 || zoomed[0] != `{"from":"14:30","to":"14:35"}` {
		t.Errorf("host tool calls = %v", zoomed)
	}
	mu.Unlock()
	if done.Usage == nil || done.Usage.InputTokens != 22 || done.Usage.OutputTokens != 14 {
		t.Errorf("usage = %+v, want the two requests' totals", done.Usage)
	}

	// What the model API saw: two requests, both carrying the host's key and
	// not the placeholder the worker sent; the tool offered under its
	// model-safe name; the tool's result in the second request.
	reqs := api.seen()
	if len(reqs) != 2 {
		t.Fatalf("the model API got %d requests, want 2", len(reqs))
	}
	for i, r := range reqs {
		if r.Auth != "Bearer HOST-KEY" || strings.Contains(r.Body, "held-by-the-host") {
			t.Errorf("request %d: Authorization %q", i, r.Auth)
		}
		if r.Path != "/v1/chat/completions" {
			t.Errorf("request %d went to %s", i, r.Path)
		}
	}
	if !strings.Contains(reqs[0].Body, `"chart__zoom"`) || !strings.Contains(reqs[0].Body, "You are a chart companion.") ||
		!strings.Contains(reqs[0].Body, "Zoom in on the spike.") {
		t.Errorf("first request = %s", reqs[0].Body)
	}
	if !strings.Contains(reqs[1].Body, "zoomed") || !strings.Contains(reqs[1].Body, "call_1") {
		t.Errorf("second request lacks the tool result: %s", reqs[1].Body)
	}

	st := s.Stats()
	if st.TurnsSucceeded != 1 || st.HostToolCalls != 1 || st.ApprovalsAllowed != 1 || st.ToolCalls != 1 {
		t.Errorf("stats = %+v", st)
	}
	if ps := proxy.Stats(); ps.Forwarded != 2 || ps.Refused != 0 {
		t.Errorf("proxy stats = %+v", ps)
	}
	_ = s.Close()
	auditMu.Lock()
	logText := audit.String()
	auditMu.Unlock()
	if strings.Contains(logText, "HOST-KEY") {
		t.Error("the host's key is in the audit log")
	}
	if n, _, err := brainbox.VerifyAuditLog(strings.NewReader(logText)); err != nil || n < 8 {
		t.Errorf("audit log: %d records, %v", n, err)
	}
	if !strings.Contains(logText, `"topology":"full_box"`) || !strings.Contains(logText, `"name":"chart.zoom"`) {
		t.Errorf("audit log lacks the box and the tool call:\n%s", logText)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	b  *strings.Builder
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

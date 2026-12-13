// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

const wait = 5 * time.Second

// fakeDriver is a driver whose behaviour each test scripts.
type fakeDriver struct {
	start  func(ctx context.Context, init *wire.Init) (*wire.Ready, error)
	prompt func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete

	host    worker.Host
	init    *wire.Init
	closed  atomic.Int32
	started atomic.Int32
}

func (d *fakeDriver) Start(ctx context.Context, init *wire.Init, host worker.Host) (*wire.Ready, error) {
	d.started.Add(1)
	d.host, d.init = host, init
	if d.start != nil {
		return d.start(ctx, init)
	}
	return &wire.Ready{Harness: "fake", HarnessVersion: "0.1", Session: "sess-1", Capabilities: []string{wire.CapResume}}, nil
}

func (d *fakeDriver) Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete {
	if d.prompt == nil {
		return &wire.TurnComplete{Text: "ok"}
	}
	return d.prompt(ctx, p, d.host)
}

func (d *fakeDriver) Close() error {
	d.closed.Add(1)
	return nil
}

func start(t *testing.T, d *fakeDriver, cfg Config) *Session {
	t.Helper()
	cfg.Launcher = Direct(d)
	if cfg.CloseGrace == 0 {
		cfg.CloseGrace = 2 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	s, err := Start(ctx, cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// next returns the next event, failing the test if none arrives in time.
func next(t *testing.T, s *Session) wire.Frame {
	t.Helper()
	select {
	case f, ok := <-s.Events():
		if !ok {
			t.Fatal("events channel closed")
		}
		return f
	case <-time.After(wait):
		t.Fatal("timed out waiting for an event")
		return nil
	}
}

// nextOf skips events until one of type T arrives.
func nextOf[T wire.Frame](t *testing.T, s *Session) T {
	t.Helper()
	for {
		if f, ok := next(t, s).(T); ok {
			return f
		}
	}
}

func prompt(t *testing.T, s *Session, text string) string {
	t.Helper()
	turn, err := s.Prompt(context.Background(), Prompt{Text: text})
	if err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	return turn
}

func TestTextTurn(t *testing.T) {
	d := &fakeDriver{prompt: func(_ context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		host.Emit(&wire.Status{Turn: p.Turn, Phase: wire.PhaseRequesting})
		host.Emit(&wire.ThoughtDelta{Turn: p.Turn, Text: "thinking"})
		host.Emit(&wire.TextDelta{Turn: p.Turn, Text: "hello "})
		host.Emit(&wire.TextDelta{Turn: p.Turn, Text: "there"})
		return &wire.TurnComplete{Text: "hello there, " + p.Text, Usage: &wire.Usage{OutputTokens: 3}}
	}}
	s := start(t, d, Config{Workspace: "/work", Model: "m1", SystemPrompt: "be brief", Resume: "old",
		Options: map[string]string{"k": "v"}})

	r := s.Ready()
	if r.Harness != "fake" || r.Session != "sess-1" || r.Protocol != wire.ProtocolVersion || !s.Has(wire.CapResume) || s.Has(wire.CapUsage) {
		t.Errorf("ready = %+v", r)
	}
	if i := d.init; i.Topology != wire.TopologyDirect || i.Workspace != "/work" || i.Model != "m1" ||
		i.SystemPrompt != "be brief" || i.Resume != "old" || i.Config["k"] != "v" || i.Protocol != wire.ProtocolVersion {
		t.Errorf("init the driver saw = %+v", i)
	}

	turn := prompt(t, s, "world")
	var types []string
	var text strings.Builder
	for {
		f := next(t, s)
		types = append(types, f.FrameType())
		if d, ok := f.(*wire.TextDelta); ok {
			text.WriteString(d.Text)
		}
		if tc, ok := f.(*wire.TurnComplete); ok {
			if tc.Turn != turn || tc.Status != wire.StatusSuccess || tc.Text != "hello there, world" || tc.Usage.OutputTokens != 3 {
				t.Errorf("turn complete = %+v", tc)
			}
			break
		}
	}
	if got := strings.Join(types, " "); got != "status thought_delta text_delta text_delta turn_complete" {
		t.Errorf("event order = %s", got)
	}
	if text.String() != "hello there" {
		t.Errorf("streamed text = %q", text.String())
	}

	// Turn ids are distinct, and a second turn works.
	turn2 := prompt(t, s, "again")
	if turn2 == turn {
		t.Errorf("two turns share the id %q", turn)
	}
	if tc := nextOf[*wire.TurnComplete](t, s); tc.Turn != turn2 {
		t.Errorf("second turn completed as %q, want %q", tc.Turn, turn2)
	}
}

func chartTools(t *testing.T, zoomed *[]string) *HostTools {
	t.Helper()
	tools := NewHostTools()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(tools.Register(wire.ToolSpec{Name: "chart.visible_range", Description: "Read the visible range.", ReadOnly: true},
		func(context.Context, json.RawMessage) (any, error) {
			return map[string]string{"from": "14:00", "to": "15:00"}, nil
		}))
	type zoomArgs struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	var mu sync.Mutex
	must(RegisterFunc(tools, wire.ToolSpec{Name: "chart.zoom", Title: "Zoom chart", Description: "Zoom the chart."},
		func(_ context.Context, a zoomArgs) (any, error) {
			if a.From >= a.To {
				return nil, errors.New("from must be before to")
			}
			mu.Lock()
			*zoomed = append(*zoomed, a.From+"-"+a.To)
			mu.Unlock()
			return "zoomed", nil
		}))
	return tools
}

func TestHostToolsRunInTheHost(t *testing.T) {
	var zoomed []string
	type call struct {
		name, args string
	}
	calls := []call{
		{"chart.visible_range", ``},
		{"chart.zoom", `{"from":"14:30","to":"14:35"}`},
		{"chart.zoom", `{"from":"15:00","to":"14:00"}`}, // handler refuses
		{"chart.zoom", `{"from":7,"to":"x"}`},           // fails the schema
		{"chart.zoom", `[1,2]`},                         // not an object
		{"chart.pan", `{}`},                             // not registered
	}
	results := make([]string, len(calls))
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		for i, c := range calls {
			// chart.zoom changes something, so the worker asks first.
			if c.name == "chart.zoom" {
				if _, err := host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: c.name, Host: true, Args: json.RawMessage(c.args)}); err != nil {
					results[i] = "FAIL " + err.Error()
					continue
				}
			}
			res, err := host.CallTool(ctx, p.Turn, c.name, json.RawMessage(c.args))
			var te *worker.ToolError
			switch {
			case errors.As(err, &te):
				results[i] = "ERR " + te.Message
			case err != nil:
				results[i] = "FAIL " + err.Error()
			default:
				results[i] = string(res)
			}
		}
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Tools: chartTools(t, &zoomed), Approve: allowAll(wire.BasisHuman)})

	// The worker is told about the tools, and which are read-only.
	if len(d.init.Tools) != 2 || d.init.Tools[0].Name != "chart.visible_range" || !d.init.Tools[0].ReadOnly ||
		d.init.Tools[1].Name != "chart.zoom" || d.init.Tools[1].ReadOnly {
		t.Fatalf("tools announced to the worker = %+v", d.init.Tools)
	}
	if !json.Valid(d.init.Tools[1].InputSchema) || !strings.Contains(string(d.init.Tools[1].InputSchema), `"from"`) {
		t.Errorf("inferred schema for chart.zoom = %s", d.init.Tools[1].InputSchema)
	}

	prompt(t, s, "go")
	nextOf[*wire.TurnComplete](t, s)

	if results[0] != `{"from":"14:00","to":"15:00"}` || results[1] != `"zoomed"` {
		t.Errorf("successful calls returned %q and %q", results[0], results[1])
	}
	if results[2] != "ERR from must be before to" {
		t.Errorf("handler error reached the worker as %q", results[2])
	}
	for i, want := range map[int]string{3: "invalid arguments", 4: "must be a JSON object", 5: `no tool named "chart.pan"`} {
		if !strings.HasPrefix(results[i], "ERR ") || !strings.Contains(results[i], want) {
			t.Errorf("call %d (%s %s) = %q, want an error mentioning %q", i, calls[i].name, calls[i].args, results[i], want)
		}
	}
	if len(zoomed) != 1 || zoomed[0] != "14:30-14:35" {
		t.Errorf("zoom handler ran for %v; only the one valid call should have reached it", zoomed)
	}
}

func approvalDriver(tools ...string) *fakeDriver {
	return &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		var out []string
		for _, tool := range tools {
			d, err := host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: tool, Host: true,
				Args: json.RawMessage(`{"n":1}`), Reason: "changes the view"})
			if err != nil {
				out = append(out, "err:"+err.Error())
				continue
			}
			out = append(out, string(d.Decision)+":"+string(d.Args)+d.Message)
		}
		return &wire.TurnComplete{Text: strings.Join(out, " | ")}
	}}
}

func TestApprovalByEvents(t *testing.T) {
	s := start(t, approvalDriver("chart.zoom", "chart.pan", "chart.zoom", "chart.pan"), Config{})
	prompt(t, s, "go")

	req := nextOf[*wire.ApprovalRequest](t, s)
	if req.ID == "" || req.Tool != "chart.zoom" || !req.Host || req.Reason != "changes the view" || string(req.Args) != `{"n":1}` {
		t.Errorf("request = %+v", req)
	}
	if err := s.Decide("nope", wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}); !errors.Is(err, ErrNoSuchApproval) {
		t.Errorf("Decide with an unknown id: %v", err)
	}
	if err := s.Decide(req.ID, wire.ApprovalDecision{Decision: "maybe"}); err == nil {
		t.Error("an invalid decision was accepted")
	}
	// Allow chart.zoom for the session, with changed arguments.
	if err := s.Decide(req.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowSession, Args: json.RawMessage(`{"n":2}`)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Decide(req.ID, wire.ApprovalDecision{Decision: wire.DecisionDeny}); !errors.Is(err, ErrNoSuchApproval) {
		t.Errorf("answering the same request twice: %v", err)
	}

	// chart.pan is a different tool: it still asks. Deny it.
	req2 := nextOf[*wire.ApprovalRequest](t, s)
	if req2.Tool != "chart.pan" {
		t.Fatalf("second request is for %q, want chart.pan", req2.Tool)
	}
	if err := s.Decide(req2.ID, wire.ApprovalDecision{Decision: wire.DecisionDeny, Message: "not now"}); err != nil {
		t.Fatal(err)
	}

	// The third call is chart.zoom again: allowed without asking. The fourth
	// is chart.pan again: a denial is not remembered, so it asks.
	f := next(t, s)
	req4, ok := f.(*wire.ApprovalRequest)
	if !ok || req4.Tool != "chart.pan" {
		t.Fatalf("after allow-for-session, next event = %#v; want a request for chart.pan only", f)
	}
	if err := s.Decide(req4.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}); err != nil {
		t.Fatal(err)
	}

	tc := nextOf[*wire.TurnComplete](t, s)
	want := `allow_session:{"n":2} | deny:not now | allow_once: | allow_once:`
	if tc.Text != want {
		t.Errorf("decisions the worker saw:\n got %s\nwant %s", tc.Text, want)
	}
}

func TestApprovalByHandler(t *testing.T) {
	var seen []string
	var mu sync.Mutex
	s := start(t, approvalDriver("chart.zoom", "rm"), Config{
		Approve: func(_ context.Context, req *wire.ApprovalRequest) wire.ApprovalDecision {
			mu.Lock()
			seen = append(seen, req.Tool)
			mu.Unlock()
			if req.Tool == "rm" {
				return DenyAll(context.Background(), req)
			}
			return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
		}})
	prompt(t, s, "go")
	// With a handler set, requests are not delivered as events.
	f := next(t, s)
	tc, ok := f.(*wire.TurnComplete)
	if !ok {
		t.Fatalf("got %#v before the turn completed; approval requests must go to the handler", f)
	}
	if !strings.HasPrefix(tc.Text, "allow_once: | deny:") {
		t.Errorf("decisions = %s", tc.Text)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, ",") != "chart.zoom,rm" {
		t.Errorf("handler saw %v", seen)
	}
}

func TestCancelEndsTheTurnAndWithdrawsItsApproval(t *testing.T) {
	cleaned := make(chan struct{})
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		host.Emit(&wire.TextDelta{Turn: p.Turn, Text: "working"})
		_, err := host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "deploy"})
		if !errors.Is(err, context.Canceled) {
			return &wire.TurnComplete{Status: wire.StatusError, Error: fmt.Sprint("approve returned ", err)}
		}
		close(cleaned)
		return &wire.TurnComplete{} // status left empty on purpose
	}}
	s := start(t, d, Config{})
	turn := prompt(t, s, "deploy it")
	req := nextOf[*wire.ApprovalRequest](t, s)

	if err := s.Cancel("some-other-turn"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-cleaned:
		t.Fatal("cancelling a different turn id cancelled the running turn")
	case <-time.After(50 * time.Millisecond):
	}

	if err := s.Cancel(turn); err != nil {
		t.Fatal(err)
	}
	if c := nextOf[*wire.ApprovalCancel](t, s); c.ID != req.ID {
		t.Errorf("withdrawn approval id = %q, want %q", c.ID, req.ID)
	}
	if tc := nextOf[*wire.TurnComplete](t, s); tc.Turn != turn || tc.Status != wire.StatusCancelled {
		t.Errorf("turn complete = %+v, want status cancelled", tc)
	}
	if err := s.Decide(req.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}); !errors.Is(err, ErrNoSuchApproval) {
		t.Errorf("deciding a withdrawn request: %v", err)
	}
	// The session is still usable.
	d.prompt = nil
	prompt(t, s, "still there?")
	if tc := nextOf[*wire.TurnComplete](t, s); tc.Status != wire.StatusSuccess {
		t.Errorf("turn after a cancel = %+v", tc)
	}
}

func TestAccessGrantsReachTheWorkerAndDefaultToNone(t *testing.T) {
	d := &fakeDriver{}
	start(t, d, Config{})
	if d.init.Access != nil || d.init.MCPServers != nil || d.init.Tools != nil {
		t.Errorf("a default session granted something: access %v, servers %v, tools %v", d.init.Access, d.init.MCPServers, d.init.Tools)
	}

	d = &fakeDriver{start: func(_ context.Context, init *wire.Init) (*wire.Ready, error) {
		// This harness has file tools but nothing for the web.
		return &wire.Ready{Harness: "fake", Access: []wire.Access{wire.AccessReadFiles}}, nil
	}}
	s := start(t, d, Config{
		Access:     []wire.Access{wire.AccessReadFiles, wire.AccessWebSearch},
		MCPServers: []wire.MCPServer{{Name: "docs", Command: "/bin/docs"}},
	})
	if len(d.init.Access) != 2 || len(d.init.MCPServers) != 1 || d.init.MCPServers[0].Command != "/bin/docs" {
		t.Errorf("worker saw access %v, servers %+v", d.init.Access, d.init.MCPServers)
	}
	// The session reports what was enabled, not what was asked for.
	if got := s.Ready().Access; len(got) != 1 || got[0] != wire.AccessReadFiles {
		t.Errorf("enabled access = %v", got)
	}
}

func TestPerTurnToolNarrowing(t *testing.T) {
	var seen []*[]string
	var mu sync.Mutex
	prompted := func(_ context.Context, p *wire.Prompt, _ worker.Host) *wire.TurnComplete {
		mu.Lock()
		seen = append(seen, p.Tools)
		mu.Unlock()
		return &wire.TurnComplete{}
	}
	// A worker that cannot narrow must not be handed a narrowed turn: it
	// would run it with every tool.
	plain := start(t, &fakeDriver{prompt: prompted}, Config{})
	if _, err := plain.Prompt(context.Background(), Prompt{Text: "x", OnlyTools: []string{"chart.zoom"}}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("narrowed prompt to a worker without tool_selection: %v", err)
	}
	if st := plain.Stats(); st.Turns != 0 || len(seen) != 0 {
		t.Errorf("the refused prompt still ran: %d turns, driver saw %d", st.Turns, len(seen))
	}

	able := &fakeDriver{prompt: prompted, start: func(context.Context, *wire.Init) (*wire.Ready, error) {
		return &wire.Ready{Harness: "fake", Capabilities: []string{wire.CapToolSelection}}, nil
	}}
	s := start(t, able, Config{})
	for _, p := range []Prompt{{Text: "all"}, {Text: "one", OnlyTools: []string{"chart.zoom"}}, {Text: "none", OnlyTools: []string{}}} {
		if _, err := s.Prompt(context.Background(), p); err != nil {
			t.Fatal(err)
		}
		nextOf[*wire.TurnComplete](t, s)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 3 || seen[0] != nil || seen[1] == nil || len(*seen[1]) != 1 || seen[2] == nil || len(*seen[2]) != 0 {
		t.Errorf("worker saw tool lists %v; want all (absent), one, and none (present but empty)", seen)
	}
}

func TestSecondPromptDuringATurnIsRefused(t *testing.T) {
	release := make(chan struct{})
	d := &fakeDriver{prompt: func(context.Context, *wire.Prompt, worker.Host) *wire.TurnComplete {
		<-release
		return &wire.TurnComplete{Text: "first"}
	}}
	s := start(t, d, Config{})
	first := prompt(t, s, "one")
	second := prompt(t, s, "two")
	tc := nextOf[*wire.TurnComplete](t, s)
	if tc.Turn != second || tc.Status != wire.StatusError || tc.ErrorKind != wire.ErrBusy {
		t.Errorf("overlapping prompt completed as %+v, want a busy error for %s", tc, second)
	}
	close(release)
	if tc := nextOf[*wire.TurnComplete](t, s); tc.Turn != first || tc.Text != "first" {
		t.Errorf("the running turn was disturbed: %+v", tc)
	}
}

func TestDriverPanicBecomesAFailedTurn(t *testing.T) {
	d := &fakeDriver{prompt: func(context.Context, *wire.Prompt, worker.Host) *wire.TurnComplete { panic("boom") }}
	s := start(t, d, Config{})
	turn := prompt(t, s, "x")
	tc := nextOf[*wire.TurnComplete](t, s)
	if tc.Turn != turn || tc.Status != wire.StatusError || tc.ErrorKind != wire.ErrInternal || !strings.Contains(tc.Error, "boom") {
		t.Errorf("turn complete = %+v", tc)
	}
}

func TestStartFailureIsTyped(t *testing.T) {
	d := &fakeDriver{start: func(context.Context, *wire.Init) (*wire.Ready, error) {
		return nil, &worker.Error{Kind: wire.ErrNotAuthenticated, Message: "run the harness's login first"}
	}}
	_, err := Start(context.Background(), Config{Launcher: Direct(d)})
	var se *StartError
	if !errors.As(err, &se) || se.Kind != wire.ErrNotAuthenticated || se.Message != "run the harness's login first" {
		t.Fatalf("Start error = %v", err)
	}
	if d.closed.Load() != 0 {
		t.Error("Close was called on a driver whose Start failed")
	}

	plain := &fakeDriver{start: func(context.Context, *wire.Init) (*wire.Ready, error) { return nil, errors.New("disk on fire") }}
	_, err = Start(context.Background(), Config{Launcher: Direct(plain)})
	if !errors.As(err, &se) || se.Kind != wire.ErrInternal || !strings.Contains(se.Message, "disk on fire") {
		t.Errorf("untyped start failure = %v", err)
	}
	if _, err := Start(context.Background(), Config{}); err == nil {
		t.Error("Start without a launcher succeeded")
	}
}

func TestCloseShutsTheWorkerDown(t *testing.T) {
	turnEnded := make(chan error, 1)
	d := &fakeDriver{prompt: func(ctx context.Context, _ *wire.Prompt, _ worker.Host) *wire.TurnComplete {
		<-ctx.Done()
		turnEnded <- ctx.Err()
		return nil
	}}
	s := start(t, d, Config{})
	prompt(t, s, "run forever")
	time.Sleep(20 * time.Millisecond)

	closed := make(chan struct{})
	go func() {
		_ = s.Close()
		_ = s.Close() // a second Close is harmless
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(wait):
		t.Fatal("Close did not return")
	}
	select {
	case <-turnEnded:
	default:
		t.Error("Close returned while the driver's turn was still running")
	}
	if n := d.closed.Load(); n != 1 {
		t.Errorf("driver Close was called %d times, want 1", n)
	}

	// The last event is an expected Exit, then the channel closes.
	var last wire.Frame
	for f := range s.Events() {
		last = f
	}
	if exit, ok := last.(*Exit); !ok || !exit.Expected || exit.Err != nil {
		t.Errorf("last event = %#v, want an expected Exit", last)
	}
	if _, err := s.Prompt(context.Background(), Prompt{Text: "x"}); !errors.Is(err, ErrClosed) {
		t.Errorf("Prompt after Close: %v", err)
	}
	if err := s.Cancel("t1"); !errors.Is(err, ErrClosed) {
		t.Errorf("Cancel after Close: %v", err)
	}
	if err := s.Decide("a1", wire.ApprovalDecision{Decision: wire.DecisionDeny}); !errors.Is(err, ErrClosed) {
		t.Errorf("Decide after Close: %v", err)
	}
}

// A host that never reads Events must still be able to Close.
func TestCloseWithUnreadEvents(t *testing.T) {
	d := &fakeDriver{prompt: func(_ context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		for range 5000 {
			host.Emit(&wire.TextDelta{Turn: p.Turn, Text: "flood"})
		}
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{CloseGrace: 100 * time.Millisecond})
	prompt(t, s, "flood me")
	time.Sleep(50 * time.Millisecond)
	closed := make(chan struct{})
	go func() { _ = s.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(wait):
		t.Fatal("Close hung because nobody was reading events")
	}
	if d.closed.Load() != 1 {
		t.Error("the driver was not closed")
	}
}

// rawLauncher hands the test the worker's end of the stream, to play a
// worker that misbehaves.
type rawLauncher struct{ play func(conn net.Conn) }

func (rawLauncher) Topology() wire.Topology { return wire.TopologyFullBox }

func (l rawLauncher) Launch(context.Context) (Worker, error) {
	host, wk := net.Pipe()
	w := &rawWorker{Conn: host, peer: wk, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		l.play(wk)
	}()
	return w, nil
}

type rawWorker struct {
	net.Conn
	peer   net.Conn
	done   chan struct{}
	killed atomic.Int32
}

func (w *rawWorker) Kill() {
	w.killed.Add(1)
	_ = w.Conn.Close()
	_ = w.peer.Close()
}
func (w *rawWorker) Wait() error { <-w.done; return nil }

func readInit(conn net.Conn) *wire.Init {
	f, _ := wire.NewConn(conn).Read()
	init, _ := f.(*wire.Init)
	return init
}

func TestWorkerSpeakingAnotherProtocolIsRefused(t *testing.T) {
	_, err := Start(context.Background(), Config{Launcher: rawLauncher{play: func(conn net.Conn) {
		readInit(conn)
		_ = wire.NewConn(conn).Write(&wire.Ready{Protocol: wire.ProtocolVersion + 1, Harness: "future"})
		_, _ = io.Copy(io.Discard, conn)
	}}})
	var se *StartError
	if !errors.As(err, &se) || se.Kind != wire.ErrProtocol {
		t.Fatalf("Start = %v, want a protocol StartError", err)
	}
}

func TestStartTimesOutAndKillsASilentWorker(t *testing.T) {
	var w *rawWorker
	l := rawLauncher{play: func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) }}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err := Start(ctx, Config{Launcher: launcherFunc(func(c context.Context) (Worker, error) {
		wk, err := l.Launch(c)
		w = wk.(*rawWorker)
		return wk, err
	})})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start = %v, want a deadline error", err)
	}
	if time.Since(began) > 2*time.Second {
		t.Errorf("Start took %v to give up", time.Since(began))
	}
	if w.killed.Load() == 0 {
		t.Error("the silent worker was left running")
	}
}

type launcherFunc func(context.Context) (Worker, error)

func (launcherFunc) Topology() wire.Topology                      { return wire.TopologyFullBox }
func (f launcherFunc) Launch(ctx context.Context) (Worker, error) { return f(ctx) }

func TestUnexpectedWorkerExit(t *testing.T) {
	s, err := Start(context.Background(), Config{Launcher: rawLauncher{play: func(conn net.Conn) {
		c := wire.NewConn(conn)
		readInit(conn)
		_ = c.Write(&wire.Ready{Protocol: wire.ProtocolVersion, Harness: "fragile"})
		_, _ = c.Read() // the prompt
		_ = c.Write(&wire.TextDelta{Turn: "t1", Text: "partial"})
		_ = conn.Close() // dies mid-turn
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if d := s.cfg.Launcher.Topology(); d != wire.TopologyFullBox {
		t.Fatalf("topology = %s", d)
	}
	prompt(t, s, "go")
	if d := nextOf[*wire.TextDelta](t, s); d.Text != "partial" {
		t.Errorf("delta before the crash = %+v", d)
	}
	exit := nextOf[*Exit](t, s)
	if exit.Expected {
		t.Error("a worker that died mid-turn was reported as an expected exit")
	}
	if _, ok := <-s.Events(); ok {
		t.Error("events channel still open after Exit")
	}
	if _, err := s.Prompt(context.Background(), Prompt{Text: "x"}); !errors.Is(err, ErrClosed) {
		t.Errorf("Prompt after the worker died: %v", err)
	}
}

func TestObserverSeesBothDirections(t *testing.T) {
	var mu sync.Mutex
	var log []string
	obs := ObserverFunc(func(dir Direction, f wire.Frame) {
		mu.Lock()
		defer mu.Unlock()
		arrow := map[Direction]string{ToWorker: "> ", FromWorker: "< ", Local: "= "}[dir]
		log = append(log, arrow+f.FrameType())
	})
	s := start(t, &fakeDriver{}, Config{Observer: obs})
	prompt(t, s, "hi")
	nextOf[*wire.TurnComplete](t, s)
	_ = s.Close()
	mu.Lock()
	defer mu.Unlock()
	if got := strings.Join(log, ", "); got != "> init, < ready, > prompt, < turn_complete, > close, = exit" {
		t.Errorf("observed frames = %s", got)
	}
}

func TestHostToolsRegisterValidation(t *testing.T) {
	tools := NewHostTools()
	h := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	bad := map[string]wire.ToolSpec{
		"empty name":        {Description: "d"},
		"upper case":        {Name: "Chart.zoom", Description: "d"},
		"three parts":       {Name: "a.b.c", Description: "d"},
		"dash":              {Name: "chart-zoom", Description: "d"},
		"too long":          {Name: "chart." + strings.Repeat("z", MaxToolNameLen), Description: "d"},
		"no description":    {Name: "chart.zoom", Description: " "},
		"schema not JSON":   {Name: "chart.zoom", Description: "d", InputSchema: json.RawMessage(`{`)},
		"schema not object": {Name: "chart.zoom", Description: "d", InputSchema: json.RawMessage(`{"type":"array"}`)},
	}
	for name, spec := range bad {
		if err := tools.Register(spec, h); err == nil {
			t.Errorf("%s: Register(%q) succeeded", name, spec.Name)
		}
	}
	if err := tools.Register(wire.ToolSpec{Name: "chart.zoom", Description: "d"}, nil); err == nil {
		t.Error("a nil handler was accepted")
	}
	if len(tools.Specs()) != 0 {
		t.Fatalf("failed registrations left tools behind: %+v", tools.Specs())
	}
	for _, ok := range []string{"zoom", "chart.zoom", "nt.context_items", "a1.b_2"} {
		if err := tools.Register(wire.ToolSpec{Name: ok, Description: "d"}, h); err != nil {
			t.Errorf("Register(%q): %v", ok, err)
		}
	}
	if err := tools.Register(wire.ToolSpec{Name: "zoom", Description: "d"}, h); err == nil {
		t.Error("a duplicate name was accepted")
	}
	if spec, ok := tools.Lookup("chart.zoom"); !ok || spec.Description != "d" {
		t.Errorf("Lookup = %+v, %v", spec, ok)
	}

	// A panicking handler is an error for the model, not a crash for the host.
	_ = tools.Register(wire.ToolSpec{Name: "explode", Description: "d"},
		func(context.Context, json.RawMessage) (any, error) { panic("kaboom") })
	if _, err := tools.Call(context.Background(), "explode", nil); err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Errorf("panicking handler: err = %v", err)
	}
	// A nil registry has no tools and refuses calls.
	var none *HostTools
	if none.Specs() != nil {
		t.Error("nil registry has specs")
	}
	if _, err := none.Call(context.Background(), "zoom", nil); err == nil {
		t.Error("a call on a nil registry succeeded")
	}
}

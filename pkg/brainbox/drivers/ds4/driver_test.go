// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package ds4

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	ds4go "github.com/NimbleMarkets/ds4go"
	"github.com/NimbleMarkets/ds4go/ds4api"
	"github.com/NimbleMarkets/ds4go/dsml"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

const wait = 5 * time.Second

// script plays the part of the model: one scripted completion per assistant
// turn, on ds4go's mock engine. Everything else is ds4go's real tool loop.
type script struct {
	mu    sync.Mutex
	steps []func(ctx context.Context) (string, error)
	calls int
}

func says(text string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return text, nil }
}

// callsTool renders a tool call the way the model would write it.
func callsTool(t *testing.T, preamble, name, args string) func(context.Context) (string, error) {
	t.Helper()
	out, err := dsml.RenderToolCalls([]dsml.ToolCall{{Name: name, Arguments: args}})
	if err != nil {
		t.Fatal(err)
	}
	return says(preamble + out)
}

func (s *script) complete(_ *ds4go.Tokens, opts ds4go.GenerateOptions) (string, error) {
	s.mu.Lock()
	s.calls++
	var step func(context.Context) (string, error)
	if len(s.steps) > 0 {
		step, s.steps = s.steps[0], s.steps[1:]
	}
	s.mu.Unlock()
	if step == nil {
		return "(script exhausted)", nil
	}
	return step(opts.Context)
}

func (s *script) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

type harness struct {
	t      *testing.T
	s      *brainbox.Session
	d      *Driver
	script *script
	mu     sync.Mutex
	zoomed []string
}

func mockEngine(t *testing.T) *ds4go.Engine {
	t.Helper()
	lib := ds4api.NewMockLibrary()
	ds4go.SetDefaultLibrary(lib)
	engine, err := lib.NewEngine(ds4go.EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	return engine
}

func chartTools(t *testing.T, h *harness) *brainbox.HostTools {
	t.Helper()
	tools := brainbox.NewHostTools()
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
	must(tools.Register(wire.ToolSpec{Name: "chart.zoom", Title: "Zoom chart", Description: "Zoom the chart.",
		InputSchema: json.RawMessage(`{"type":"object","required":["from","to"],"properties":{"from":{"type":"string"},"to":{"type":"string"}}}`)},
		func(_ context.Context, args json.RawMessage) (any, error) {
			var a struct{ From, To string }
			_ = json.Unmarshal(args, &a)
			if a.From >= a.To {
				return nil, errors.New("from must be before to")
			}
			h.mu.Lock()
			h.zoomed = append(h.zoomed, a.From+"-"+a.To)
			h.mu.Unlock()
			return "zoomed", nil
		}))
	return tools
}

func start(t *testing.T, cfg brainbox.Config, opts Options, steps ...func(context.Context) (string, error)) *harness {
	t.Helper()
	h := &harness{t: t, script: &script{steps: steps}}
	if opts.Engine == nil {
		opts.Engine = mockEngine(t)
	}
	opts.CompleteFunc = h.script.complete
	h.d = New(opts)
	cfg.Launcher = brainbox.Direct(h.d)
	if cfg.Tools == nil {
		cfg.Tools = chartTools(t, h)
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	s, err := brainbox.Start(ctx, cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h.s = s
	return h
}

func (h *harness) prompt(p brainbox.Prompt) string {
	h.t.Helper()
	turn, err := h.s.Prompt(context.Background(), p)
	if err != nil {
		h.t.Fatalf("Prompt: %v", err)
	}
	return turn
}

func (h *harness) turn(decide func(*wire.ApprovalRequest) wire.ApprovalDecision) ([]wire.Frame, *wire.TurnComplete) {
	h.t.Helper()
	var frames []wire.Frame
	for {
		select {
		case f, ok := <-h.s.Events():
			if !ok {
				h.t.Fatal("events closed")
			}
			frames = append(frames, f)
			switch f := f.(type) {
			case *wire.ApprovalRequest:
				if decide == nil {
					h.t.Fatalf("unexpected approval request: %+v", f)
				}
				if err := h.s.Decide(f.ID, decide(f)); err != nil {
					h.t.Fatal(err)
				}
			case *wire.TurnComplete:
				return frames, f
			}
		case <-time.After(wait):
			h.t.Fatalf("timed out; frames so far: %v", types(frames))
		}
	}
}

func types(frames []wire.Frame) []string {
	out := make([]string, len(frames))
	for i, f := range frames {
		out[i] = f.FrameType()
		if tf, ok := f.(*wire.Tool); ok {
			out[i] = "tool:" + tf.Phase + ":" + tf.Name
		}
	}
	return out
}

func of[T wire.Frame](frames []wire.Frame) []T {
	var out []T
	for _, f := range frames {
		if v, ok := f.(T); ok {
			out = append(out, v)
		}
	}
	return out
}

func text(frames []wire.Frame) string {
	var b strings.Builder
	for _, d := range of[*wire.TextDelta](frames) {
		b.WriteString(d.Text)
	}
	return b.String()
}

// transcript flattens the driver's remembered conversation for searching.
func (h *harness) transcript() string {
	var b strings.Builder
	for _, m := range h.d.history {
		fmt.Fprintf(&b, "[%s] %s", m.Role, m.Content)
		for _, c := range m.ToolCalls {
			fmt.Fprintf(&b, " <call %s %s>", c.Name, c.Arguments)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func allow(*wire.ApprovalRequest) wire.ApprovalDecision {
	return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
}

func TestTextTurn(t *testing.T) {
	h := start(t, brainbox.Config{SystemPrompt: "Be brief.", Access: wire.AllAccess}, Options{}, says("hello there"))
	r := h.s.Ready()
	if r.Harness != HarnessName || r.Session == "" || len(r.Access) != 0 {
		t.Errorf("ready = %+v", r)
	}
	if h.s.Has(wire.CapResume) || h.s.Has(wire.CapUsage) || h.s.Has(wire.CapMCPServers) || !h.s.Has(wire.CapToolSelection) {
		t.Errorf("capabilities = %v", r.Capabilities)
	}
	turn := h.prompt(brainbox.Prompt{Text: "say hello"})
	frames, tc := h.turn(nil)
	if tc.Turn != turn || tc.Status != wire.StatusSuccess || tc.Text != "hello there" || tc.Usage != nil {
		t.Errorf("turn = %+v", tc)
	}
	// The reply reaches the host once, even with no live stream.
	if got := text(frames); got != "hello there" {
		t.Errorf("text delivered = %q", got)
	}
}

func TestToolsRunInTheHostBehindApproval(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{},
		callsTool(t, "", "chart__visible_range", `{}`),
		callsTool(t, "Zooming. ", "chart__zoom", `{"from":"14:30","to":"14:35"}`),
		says("Done."))
	turn := h.prompt(brainbox.Prompt{Text: "zoom in"})
	var asked []*wire.ApprovalRequest
	frames, tc := h.turn(func(req *wire.ApprovalRequest) wire.ApprovalDecision {
		asked = append(asked, req)
		return allow(req)
	})

	var seq []string
	for _, name := range types(frames) {
		if strings.HasPrefix(name, "tool:") || name == "approval_request" {
			seq = append(seq, name)
		}
	}
	want := "tool:started:chart.visible_range tool:completed:chart.visible_range " +
		"tool:started:chart.zoom approval_request tool:completed:chart.zoom"
	if got := strings.Join(seq, " "); got != want {
		t.Errorf("sequence:\n got %s\nwant %s", got, want)
	}
	// Only the tool that changes something asked, under the host's name.
	if len(asked) != 1 || asked[0].Tool != "chart.zoom" || !asked[0].Host || asked[0].Turn != turn ||
		asked[0].Title != "Zoom chart" || string(asked[0].Args) != `{"from":"14:30","to":"14:35"}` {
		t.Errorf("approval requests = %+v", asked)
	}
	tools := of[*wire.Tool](frames)
	if tools[0].ID == "" || tools[0].ID != tools[1].ID || tools[2].ID != tools[3].ID || tools[2].ID != asked[0].ToolCall || tools[0].ID == tools[2].ID {
		t.Errorf("call ids do not pair up: %q %q %q %q, approval %q", tools[0].ID, tools[1].ID, tools[2].ID, tools[3].ID, asked[0].ToolCall)
	}
	if tools[1].Result != `{"from":"14:00","to":"15:00"}` || tools[3].Result != "zoomed" || tools[3].IsError {
		t.Errorf("tool results = %q, %q", tools[1].Result, tools[3].Result)
	}
	if !slices.Equal(h.zoomed, []string{"14:30-14:35"}) {
		t.Errorf("zoom handler calls = %v", h.zoomed)
	}
	if tc.Status != wire.StatusSuccess || tc.Text != "Done." || len(tc.Denied) != 0 {
		t.Errorf("turn = %+v", tc)
	}
	if got := text(frames); got != "Zooming.\n\nDone." {
		t.Errorf("text delivered = %q", got)
	}
	// The tool results went back to the model as the conversation's next turns.
	tr := h.transcript()
	for _, wantIn := range []string{"[user] zoom in", `[tool] {"from":"14:00","to":"15:00"}`, "[tool] zoomed", "[assistant] Done."} {
		if !strings.Contains(tr, wantIn) {
			t.Errorf("conversation lacks %q:\n%s", wantIn, tr)
		}
	}
	if st := h.s.Stats(); st.HostToolCalls != 2 || st.ToolCalls != 2 || st.ApprovalsAllowed != 1 {
		t.Errorf("session stats = %+v", st)
	}
}

func TestDeniedAndFailedToolsGoBackToTheModel(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{},
		callsTool(t, "", "chart__zoom", `{"from":"14:30","to":"14:35"}`),
		callsTool(t, "", "chart__zoom", `{"from":"16:00","to":"15:00"}`),
		says("I could not zoom."))
	h.prompt(brainbox.Prompt{Text: "zoom"})
	n := 0
	frames, tc := h.turn(func(*wire.ApprovalRequest) wire.ApprovalDecision {
		n++
		if n == 1 {
			return wire.ApprovalDecision{Decision: wire.DecisionDeny, Message: "not now"}
		}
		return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
	})
	var done []*wire.Tool
	for _, tf := range of[*wire.Tool](frames) {
		if tf.Phase == wire.ToolCompleted {
			done = append(done, tf)
		}
	}
	if len(done) != 2 || !done[0].IsError || done[0].Result != "not now" || !done[1].IsError || done[1].Result != "from must be before to" {
		t.Fatalf("completed tool frames = %+v", done)
	}
	if len(h.zoomed) != 0 {
		t.Errorf("the handler ran for a denied or failed call: %v", h.zoomed)
	}
	// A refusal or failure does not end the turn: the model is told and
	// carries on. (ds4go would abort its loop on a tool error.)
	if tc.Status != wire.StatusSuccess || tc.Text != "I could not zoom." || len(tc.Denied) != 1 || tc.Denied[0] != done[0].ID {
		t.Errorf("turn = %+v", tc)
	}
	tr := h.transcript()
	if !strings.Contains(tr, "[tool] Error: not now") || !strings.Contains(tr, "[tool] Error: from must be before to") {
		t.Errorf("the model was not told what happened:\n%s", tr)
	}
}

func TestConversationCarriesAcrossTurns(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{}, says("The word is kumquat."), says("kumquat"))
	h.prompt(brainbox.Prompt{Text: "remember kumquat"})
	h.turn(nil)
	h.prompt(brainbox.Prompt{Text: "what was the word?"})
	if _, tc := h.turn(nil); tc.Text != "kumquat" {
		t.Errorf("second turn = %+v", tc)
	}
	want := "[user] remember kumquat\n[assistant] The word is kumquat.\n[user] what was the word?\n[assistant] kumquat\n"
	if got := h.transcript(); got != want {
		t.Errorf("conversation:\n%s\nwant:\n%s", got, want)
	}
}

func TestPerTurnToolNarrowing(t *testing.T) {
	// The model calls chart.zoom in a turn where only chart.visible_range
	// was offered. ds4go refuses a call to a tool it was not given, so the
	// turn fails, and the tool never runs.
	h := start(t, brainbox.Config{}, Options{},
		callsTool(t, "", "chart__zoom", `{"from":"14:30","to":"14:35"}`),
		callsTool(t, "", "chart__visible_range", `{}`), says("ok"),
		callsTool(t, "", "chart__visible_range", `{}`))
	h.prompt(brainbox.Prompt{Text: "zoom anyway", OnlyTools: []string{"chart.visible_range"}})
	frames, tc := h.turn(nil)
	if tc.Status != wire.StatusError || len(h.zoomed) != 0 || len(of[*wire.ApprovalRequest](frames)) != 0 || len(of[*wire.Tool](frames)) != 0 {
		t.Errorf("a withheld tool: turn %+v, zoomed %v, frames %v", tc, h.zoomed, types(frames))
	}
	// The offered tool works in a narrowed turn.
	h.prompt(brainbox.Prompt{Text: "read it", OnlyTools: []string{"chart.visible_range", "not.registered"}})
	if frames, tc := h.turn(nil); tc.Status != wire.StatusSuccess || len(of[*wire.Tool](frames)) != 2 {
		t.Errorf("narrowed turn = %+v, frames %v", tc, types(frames))
	}
	// And with no tools offered at all, not even the read-only one.
	h.prompt(brainbox.Prompt{Text: "read it again", OnlyTools: []string{}})
	if frames, tc := h.turn(nil); tc.Status != wire.StatusError || len(of[*wire.Tool](frames)) != 0 {
		t.Errorf("turn with no tools = %+v, frames %v", tc, types(frames))
	}
}

func TestCancelLeavesTheConversationUntouched(t *testing.T) {
	blocked := func(ctx context.Context) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	h := start(t, brainbox.Config{}, Options{}, blocked, says("fresh"))
	turn := h.prompt(brainbox.Prompt{Text: "CANCELLED-PROMPT"})
	deadline := time.Now().Add(wait)
	for h.script.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := h.s.Cancel(turn); err != nil {
		t.Fatal(err)
	}
	if _, tc := h.turn(nil); tc.Status != wire.StatusCancelled {
		t.Fatalf("turn = %+v, want cancelled", tc)
	}
	h.prompt(brainbox.Prompt{Text: "next"})
	if _, tc := h.turn(nil); tc.Status != wire.StatusSuccess || tc.Text != "fresh" {
		t.Errorf("turn after cancel = %+v", tc)
	}
	if tr := h.transcript(); strings.Contains(tr, "CANCELLED-PROMPT") {
		t.Errorf("the cancelled turn is in the conversation:\n%s", tr)
	}
}

func TestEngineFailure(t *testing.T) {
	broken := func(context.Context) (string, error) { return "", errors.New("gpu fell over") }
	full := func(context.Context) (string, error) { return "", ds4go.ErrContextFull }
	h := start(t, brainbox.Config{}, Options{}, broken, full, says("recovered"))
	h.prompt(brainbox.Prompt{Text: "FAILED-PROMPT"})
	if _, tc := h.turn(nil); tc.Status != wire.StatusError || tc.ErrorKind != wire.ErrModel || !strings.Contains(tc.Error, "gpu fell over") {
		t.Errorf("turn = %+v", tc)
	}
	h.prompt(brainbox.Prompt{Text: "too long"})
	if _, tc := h.turn(nil); tc.Status != wire.StatusError || !strings.Contains(tc.Error, "new session") {
		t.Errorf("context-full turn = %+v", tc)
	}
	h.prompt(brainbox.Prompt{Text: "again"})
	if _, tc := h.turn(nil); tc.Text != "recovered" {
		t.Errorf("turn after failures = %+v", tc)
	}
	if tr := h.transcript(); strings.Contains(tr, "FAILED-PROMPT") || strings.Contains(tr, "too long") {
		t.Errorf("a failed turn is in the conversation:\n%s", tr)
	}
}

func TestRunawayAgentIsStopped(t *testing.T) {
	loop := callsTool(t, "", "chart__visible_range", `{}`)
	steps := make([]func(context.Context) (string, error), 50)
	for i := range steps {
		steps[i] = loop
	}
	h := start(t, brainbox.Config{}, Options{MaxRounds: 4}, steps...)
	h.prompt(brainbox.Prompt{Text: "loop"})
	_, tc := h.turn(nil)
	if n := h.script.count(); n != 4 {
		t.Errorf("the model was asked %d times, want it stopped at 4", n)
	}
	if tc.Status != wire.StatusError || !strings.Contains(tc.Error, "maximum rounds") {
		t.Errorf("turn = %+v", tc)
	}
}

func TestUnsupportedRequestsAreRefused(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{})
	h.prompt(brainbox.Prompt{Text: "x", OutputSchema: json.RawMessage(`{"type":"object"}`)})
	if _, tc := h.turn(nil); tc.ErrorKind != wire.ErrUnsupported {
		t.Errorf("structured output: %+v", tc)
	}
	h.prompt(brainbox.Prompt{Text: "x", Attachments: []wire.Attachment{{MediaType: "image/png", Data: []byte{1}}}})
	if _, tc := h.turn(nil); tc.ErrorKind != wire.ErrUnsupported {
		t.Errorf("attachments: %+v", tc)
	}
	if h.script.count() != 0 {
		t.Error("a refused prompt still reached the model")
	}
}

func TestStartRefusals(t *testing.T) {
	colliding := brainbox.NewHostTools()
	nop := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	_ = colliding.Register(wire.ToolSpec{Name: "a.b", Description: "d"}, nop)
	_ = colliding.Register(wire.ToolSpec{Name: "a__b", Description: "d"}, nop)

	engine := mockEngine(t)
	cases := map[string]struct {
		opts Options
		cfg  brainbox.Config
		kind wire.ErrorKind
	}{
		"no engine":       {Options{}, brainbox.Config{}, wire.ErrInternal},
		"resume":          {Options{Engine: engine}, brainbox.Config{Resume: "abc"}, wire.ErrUnsupported},
		"MCP servers":     {Options{Engine: engine}, brainbox.Config{MCPServers: []wire.MCPServer{{Name: "docs", Command: "/bin/x"}}}, wire.ErrUnsupported},
		"another model":   {Options{Engine: engine}, brainbox.Config{Model: "some-other-model"}, wire.ErrUnsupported},
		"colliding names": {Options{Engine: engine}, brainbox.Config{Tools: colliding}, wire.ErrUnsupported},
	}
	for name, c := range cases {
		c.cfg.Launcher = brainbox.Direct(New(c.opts))
		s, err := brainbox.Start(context.Background(), c.cfg)
		var se *brainbox.StartError
		if err == nil {
			_ = s.Close()
			t.Errorf("%s: Start succeeded", name)
		} else if !errors.As(err, &se) || se.Kind != c.kind {
			t.Errorf("%s: error = %v, want kind %s", name, err, c.kind)
		}
	}
}

// Two sessions share one engine, and closing one leaves the other working.
func TestSessionsShareAnEngine(t *testing.T) {
	engine := mockEngine(t)
	a := start(t, brainbox.Config{}, Options{Engine: engine}, says("from a"), says("a again"))
	b := start(t, brainbox.Config{}, Options{Engine: engine}, says("from b"))
	a.prompt(brainbox.Prompt{Text: "hi"})
	b.prompt(brainbox.Prompt{Text: "hi"})
	if _, tc := a.turn(nil); tc.Text != "from a" {
		t.Errorf("session a = %+v", tc)
	}
	if _, tc := b.turn(nil); tc.Text != "from b" {
		t.Errorf("session b = %+v", tc)
	}
	_ = b.s.Close()
	_ = b.s.Close()
	a.prompt(brainbox.Prompt{Text: "still there?"})
	if _, tc := a.turn(nil); tc.Status != wire.StatusSuccess || tc.Text != "a again" {
		t.Errorf("session a after b closed = %+v", tc)
	}
}

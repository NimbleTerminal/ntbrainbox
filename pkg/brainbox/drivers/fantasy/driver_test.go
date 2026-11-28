// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package fantasy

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

	charm "charm.land/fantasy"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

const wait = 5 * time.Second

// scriptModel is a language model that plays back scripted responses, one
// per model request, and records every request it was sent. No network.
type scriptModel struct {
	mu    sync.Mutex
	steps []step
	calls []charm.Call
}

// step is one scripted model response.
type step struct {
	parts []charm.StreamPart
	// block makes the response hang until the request is cancelled.
	block bool
	// fail makes the request fail outright.
	fail error
	// loop repeats this step forever instead of moving on.
	loop bool
}

func say(text string) step {
	return step{parts: []charm.StreamPart{
		{Type: charm.StreamPartTypeTextStart, ID: "txt"},
		{Type: charm.StreamPartTypeTextDelta, ID: "txt", Delta: text},
		{Type: charm.StreamPartTypeTextEnd, ID: "txt"},
		{Type: charm.StreamPartTypeFinish, FinishReason: charm.FinishReasonStop,
			Usage: charm.Usage{InputTokens: 10, OutputTokens: 4, CacheReadTokens: 2, CacheCreationTokens: 1}},
	}}
}

type toolCall struct{ id, name, input string }

func call(calls ...toolCall) step {
	var parts []charm.StreamPart
	for _, c := range calls {
		parts = append(parts, charm.StreamPart{Type: charm.StreamPartTypeToolCall, ID: c.id, ToolCallName: c.name, ToolCallInput: c.input})
	}
	parts = append(parts, charm.StreamPart{Type: charm.StreamPartTypeFinish, FinishReason: charm.FinishReasonToolCalls,
		Usage: charm.Usage{InputTokens: 20, OutputTokens: 6}})
	return step{parts: parts}
}

func (m *scriptModel) Provider() string { return "script" }
func (m *scriptModel) Model() string    { return "test-model" }

func (m *scriptModel) Generate(context.Context, charm.Call) (*charm.Response, error) {
	return nil, errors.New("scriptModel: only streaming is scripted")
}
func (m *scriptModel) GenerateObject(context.Context, charm.ObjectCall) (*charm.ObjectResponse, error) {
	return nil, errors.New("scriptModel: objects are not scripted")
}
func (m *scriptModel) StreamObject(context.Context, charm.ObjectCall) (charm.ObjectStreamResponse, error) {
	return nil, errors.New("scriptModel: objects are not scripted")
}

func (m *scriptModel) Stream(ctx context.Context, c charm.Call) (charm.StreamResponse, error) {
	m.mu.Lock()
	m.calls = append(m.calls, c)
	var s step
	switch {
	case len(m.steps) == 0:
		s = say("(script exhausted)")
	case m.steps[0].loop:
		s = m.steps[0]
	default:
		s, m.steps = m.steps[0], m.steps[1:]
	}
	m.mu.Unlock()
	if s.fail != nil {
		return nil, s.fail
	}
	return func(yield func(charm.StreamPart) bool) {
		if s.block {
			<-ctx.Done()
			yield(charm.StreamPart{Type: charm.StreamPartTypeError, Error: ctx.Err()})
			return
		}
		for _, p := range s.parts {
			if !yield(p) {
				return
			}
		}
	}, nil
}

// request returns the i-th model request, flattened to JSON for searching,
// and the names of the tools it offered.
func (m *scriptModel) request(t *testing.T, i int) (prompt string, tools []string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if i >= len(m.calls) {
		t.Fatalf("the model got %d requests, want at least %d", len(m.calls), i+1)
	}
	b, err := json.Marshal(m.calls[i].Prompt)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range m.calls[i].Tools {
		tools = append(tools, tool.GetName())
	}
	return string(b), tools
}

func (m *scriptModel) requests() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.calls)
}

type harness struct {
	t      *testing.T
	s      *brainbox.Session
	model  *scriptModel
	mu     sync.Mutex
	zoomed []string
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

func start(t *testing.T, cfg brainbox.Config, opts Options, steps ...step) *harness {
	t.Helper()
	h := &harness{t: t, model: &scriptModel{steps: steps}}
	if opts.Model == nil {
		opts.Model = h.model
	}
	cfg.Launcher = brainbox.Direct(New(opts))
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

// turn collects frames up to the TurnComplete, answering approval requests
// with decide.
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

func allow(*wire.ApprovalRequest) wire.ApprovalDecision {
	return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
}

func TestTextTurn(t *testing.T) {
	thinking := step{parts: []charm.StreamPart{
		{Type: charm.StreamPartTypeReasoningStart, ID: "r"},
		{Type: charm.StreamPartTypeReasoningDelta, ID: "r", Delta: "let me think"},
		{Type: charm.StreamPartTypeReasoningEnd, ID: "r"},
		{Type: charm.StreamPartTypeTextStart, ID: "txt"},
		{Type: charm.StreamPartTypeTextDelta, ID: "txt", Delta: "hello "},
		{Type: charm.StreamPartTypeTextDelta, ID: "txt", Delta: "there"},
		{Type: charm.StreamPartTypeTextEnd, ID: "txt"},
		{Type: charm.StreamPartTypeFinish, FinishReason: charm.FinishReasonStop,
			Usage: charm.Usage{InputTokens: 10, OutputTokens: 4, CacheReadTokens: 2, CacheCreationTokens: 1}},
	}}
	// Access is granted but this harness has no tools of its own to enable.
	h := start(t, brainbox.Config{SystemPrompt: "Be brief.", Access: wire.AllAccess}, Options{}, thinking)

	r := h.s.Ready()
	if r.Harness != HarnessName || r.Model != "script/test-model" || r.Session == "" || len(r.Access) != 0 {
		t.Errorf("ready = %+v", r)
	}
	if h.s.Has(wire.CapResume) || h.s.Has(wire.CapMCPServers) || !h.s.Has(wire.CapToolSelection) || !h.s.Has(wire.CapUsage) || !h.s.Has(wire.CapAttachments) {
		t.Errorf("capabilities = %v", r.Capabilities)
	}

	turn := h.prompt(brainbox.Prompt{Text: "say hello"})
	frames, tc := h.turn(nil)
	if got := strings.Join(types(frames), " "); got != "status thought_delta text_delta text_delta turn_complete" {
		t.Errorf("frames = %s", got)
	}
	if of[*wire.ThoughtDelta](frames)[0].Text != "let me think" {
		t.Errorf("thought = %+v", of[*wire.ThoughtDelta](frames)[0])
	}
	if tc.Turn != turn || tc.Status != wire.StatusSuccess || tc.Text != "hello there" {
		t.Errorf("turn = %+v", tc)
	}
	want := wire.Usage{InputTokens: 10, OutputTokens: 4, CacheReadTokens: 2, CacheWriteTokens: 1}
	if tc.Usage == nil || *tc.Usage != want || tc.CostUSD != 0 {
		t.Errorf("usage = %+v, cost %v", tc.Usage, tc.CostUSD)
	}
	prompt, tools := h.model.request(t, 0)
	if !strings.Contains(prompt, "Be brief.") || !strings.Contains(prompt, "say hello") {
		t.Errorf("model request = %s", prompt)
	}
	// The model is offered the host tools under names its API accepts.
	if !slices.Equal(tools, []string{"chart__visible_range", "chart__zoom"}) {
		t.Errorf("tools offered = %v", tools)
	}
}

func TestToolsRunInTheHostBehindApproval(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{},
		call(toolCall{"c1", "chart__visible_range", `{}`}, toolCall{"c2", "chart__zoom", `{"from":"14:30","to":"14:35"}`}),
		say("done"))
	turn := h.prompt(brainbox.Prompt{Text: "zoom in"})
	var asked []*wire.ApprovalRequest
	frames, tc := h.turn(func(req *wire.ApprovalRequest) wire.ApprovalDecision {
		asked = append(asked, req)
		return allow(req)
	})

	want := "status tool:started:chart.visible_range tool:completed:chart.visible_range " +
		"tool:started:chart.zoom approval_request tool:completed:chart.zoom status text_delta turn_complete"
	if got := strings.Join(types(frames), " "); got != want {
		t.Errorf("frames:\n got %s\nwant %s", got, want)
	}
	// Only the tool that changes something asked.
	if len(asked) != 1 || asked[0].Tool != "chart.zoom" || !asked[0].Host || asked[0].ToolCall != "c2" ||
		asked[0].Turn != turn || asked[0].Title != "Zoom chart" || string(asked[0].Args) != `{"from":"14:30","to":"14:35"}` {
		t.Errorf("approval requests = %+v", asked)
	}
	tools := of[*wire.Tool](frames)
	if tools[1].Result != `{"from":"14:00","to":"15:00"}` || tools[3].Result != "zoomed" || tools[3].IsError || !tools[0].Host {
		t.Errorf("tool results = %q, %q", tools[1].Result, tools[3].Result)
	}
	if !slices.Equal(h.zoomed, []string{"14:30-14:35"}) {
		t.Errorf("zoom handler calls = %v", h.zoomed)
	}
	if tc.Status != wire.StatusSuccess || tc.Text != "done" || len(tc.Denied) != 0 {
		t.Errorf("turn = %+v", tc)
	}
	// Usage is the total over both model requests.
	if tc.Usage.InputTokens != 30 || tc.Usage.OutputTokens != 10 {
		t.Errorf("usage = %+v, want the sum of both steps", tc.Usage)
	}
	// The model's second request carries the tool results back to it.
	second, _ := h.model.request(t, 1)
	if !strings.Contains(second, "zoomed") || !strings.Contains(second, `14:00`) {
		t.Errorf("second model request lacks the tool results: %s", second)
	}
	if st := h.s.Stats(); st.HostToolCalls != 2 || st.ToolCalls != 2 || st.ApprovalsAllowed != 1 {
		t.Errorf("session stats = %+v", st)
	}
}

func TestDeniedAndFailedToolsGoBackToTheModel(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{},
		call(toolCall{"c1", "chart__zoom", `{"from":"14:30","to":"14:35"}`}),
		call(toolCall{"c2", "chart__zoom", `{"from":"16:00","to":"15:00"}`}),
		call(toolCall{"c3", "chart__zoom", `not json`}),
		say("I could not zoom."))
	h.prompt(brainbox.Prompt{Text: "zoom"})
	n := 0
	frames, tc := h.turn(func(*wire.ApprovalRequest) wire.ApprovalDecision {
		n++
		if n == 1 {
			return wire.ApprovalDecision{Decision: wire.DecisionDeny, Message: "not now"}
		}
		return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
	})

	done := []*wire.Tool{}
	for _, tf := range of[*wire.Tool](frames) {
		if tf.Phase == wire.ToolCompleted {
			done = append(done, tf)
		}
	}
	// The malformed call is refused before it counts as a call at all.
	if len(done) != 2 || !done[0].IsError || done[0].Result != "not now" || !done[1].IsError || done[1].Result != "from must be before to" {
		t.Fatalf("completed tool frames = %+v", done)
	}
	if len(h.zoomed) != 0 {
		t.Errorf("the handler ran for a denied or invalid call: %v", h.zoomed)
	}
	if tc.Status != wire.StatusSuccess || tc.Text != "I could not zoom." || !slices.Equal(tc.Denied, []string{"c1"}) {
		t.Errorf("turn = %+v", tc)
	}
	// Each outcome reached the model as that call's result, so it could react.
	// (Fantasy itself rejects arguments that are not JSON, in its own words.)
	for i, want := range []string{"not now", "from must be before to", "invalid JSON input"} {
		if req, _ := h.model.request(t, i+1); !strings.Contains(req, want) {
			t.Errorf("model request %d lacks %q", i+1, want)
		}
	}
	if n != 2 {
		t.Errorf("%d approval requests, want 2: the malformed call must not ask", n)
	}
}

func TestApprovalCanChangeTheArguments(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{}, call(toolCall{"c1", "chart__zoom", `{"from":"14:30","to":"14:35"}`}), say("ok"))
	h.prompt(brainbox.Prompt{Text: "zoom"})
	h.turn(func(*wire.ApprovalRequest) wire.ApprovalDecision {
		return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce, Args: json.RawMessage(`{"from":"09:00","to":"10:00"}`)}
	})
	if !slices.Equal(h.zoomed, []string{"09:00-10:00"}) {
		t.Errorf("handler ran with %v, want the approver's arguments", h.zoomed)
	}
}

func TestConversationCarriesAcrossTurns(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{}, say("The word is kumquat."), say("kumquat"))
	h.prompt(brainbox.Prompt{Text: "remember kumquat"})
	h.turn(nil)
	h.prompt(brainbox.Prompt{Text: "what was the word?"})
	_, tc := h.turn(nil)
	if tc.Text != "kumquat" {
		t.Errorf("second turn = %+v", tc)
	}
	second, _ := h.model.request(t, 1)
	for _, want := range []string{"remember kumquat", "The word is kumquat.", "what was the word?"} {
		if !strings.Contains(second, want) {
			t.Errorf("second request lacks %q: %s", want, second)
		}
	}
	if strings.Index(second, "remember kumquat") > strings.Index(second, "what was the word?") {
		t.Error("history is out of order")
	}
}

func TestPerTurnToolNarrowing(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{}, say("a"), say("b"), say("c"),
		call(toolCall{"c1", "chart__zoom", `{"from":"14:30","to":"14:35"}`}), say("d"))
	cases := []struct {
		only []string
		want []string
	}{
		{nil, []string{"chart__visible_range", "chart__zoom"}},
		{[]string{"chart.visible_range", "not.registered"}, []string{"chart__visible_range"}},
		{[]string{}, nil},
	}
	for i, c := range cases {
		h.prompt(brainbox.Prompt{Text: "x", OnlyTools: c.only})
		h.turn(nil)
		if _, tools := h.model.request(t, i); !slices.Equal(tools, c.want) {
			t.Errorf("OnlyTools %v: model was offered %v, want %v", c.only, tools, c.want)
		}
	}
	// A model that calls a tool it was not offered this turn gets nowhere.
	h.prompt(brainbox.Prompt{Text: "zoom anyway", OnlyTools: []string{"chart.visible_range"}})
	frames, _ := h.turn(nil)
	if len(h.zoomed) != 0 || len(of[*wire.ApprovalRequest](frames)) != 0 {
		t.Errorf("a tool withheld this turn still ran: zoomed %v, frames %v", h.zoomed, types(frames))
	}
}

func TestCancelLeavesTheConversationUntouched(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{}, step{block: true}, say("fresh"))
	turn := h.prompt(brainbox.Prompt{Text: "CANCELLED-PROMPT"})
	deadline := time.Now().Add(wait)
	for h.model.requests() == 0 && time.Now().Before(deadline) {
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
	if req, _ := h.model.request(t, 1); strings.Contains(req, "CANCELLED-PROMPT") {
		t.Errorf("the cancelled turn leaked into the next request: %s", req)
	}
}

func TestModelFailure(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{}, step{fail: errors.New("upstream is down")}, say("recovered"))
	h.prompt(brainbox.Prompt{Text: "FAILED-PROMPT"})
	_, tc := h.turn(nil)
	if tc.Status != wire.StatusError || tc.ErrorKind != wire.ErrModel || !strings.Contains(tc.Error, "upstream is down") {
		t.Errorf("turn = %+v", tc)
	}
	h.prompt(brainbox.Prompt{Text: "again"})
	if _, tc := h.turn(nil); tc.Text != "recovered" {
		t.Errorf("turn after a failure = %+v", tc)
	}
	if req, _ := h.model.request(t, 1); strings.Contains(req, "FAILED-PROMPT") {
		t.Error("the failed turn leaked into the conversation")
	}
}

func TestRunawayAgentIsStoppedAtMaxSteps(t *testing.T) {
	forever := call(toolCall{"c", "chart__visible_range", `{}`})
	forever.loop = true
	h := start(t, brainbox.Config{}, Options{MaxSteps: 4}, forever)
	h.prompt(brainbox.Prompt{Text: "loop"})
	_, tc := h.turn(nil)
	if n := h.model.requests(); n != 4 {
		t.Errorf("the model was called %d times, want it stopped at 4", n)
	}
	if tc.Status != wire.StatusSuccess {
		t.Errorf("turn = %+v", tc)
	}
}

func TestHostBudgetStopsARunawayAgentToo(t *testing.T) {
	forever := call(toolCall{"c", "chart__visible_range", `{}`})
	forever.loop = true
	h := start(t, brainbox.Config{Budget: brainbox.Budget{MaxToolCallsPerTurn: 3}}, Options{MaxSteps: 1000}, forever)
	h.prompt(brainbox.Prompt{Text: "loop"})
	frames, tc := h.turn(nil)
	if tc.Status != wire.StatusCancelled || len(of[*brainbox.BudgetExceeded](frames)) != 1 {
		t.Errorf("turn = %+v, frames %v", tc, types(frames))
	}
	if n := h.model.requests(); n > 20 {
		t.Errorf("the model was called %d times before the budget stopped it", n)
	}
}

func TestUnsupportedRequestsAreRefused(t *testing.T) {
	h := start(t, brainbox.Config{}, Options{})
	h.prompt(brainbox.Prompt{Text: "x", OutputSchema: json.RawMessage(`{"type":"object"}`)})
	if _, tc := h.turn(nil); tc.ErrorKind != wire.ErrUnsupported {
		t.Errorf("structured output: %+v", tc)
	}
	h.prompt(brainbox.Prompt{Text: "x", Attachments: []wire.Attachment{{MediaType: "image/png"}}})
	if _, tc := h.turn(nil); tc.ErrorKind != wire.ErrProtocol {
		t.Errorf("empty attachment: %+v", tc)
	}
	if h.model.requests() != 0 {
		t.Error("a refused prompt still reached the model")
	}
}

func TestAttachmentsAndToolImages(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 1, 2}
	tools := brainbox.NewHostTools()
	_ = tools.Register(wire.ToolSpec{Name: "nt.snapshot", Description: "Snap.", ReadOnly: true},
		func(ctx context.Context, _ json.RawMessage) (any, error) {
			ci, _ := brainbox.CallFrom(ctx)
			return []brainbox.Content{
				{Text: "cap:" + ci.ToolCall},
				{Image: &brainbox.Image{MediaType: "image/png", Data: png}},
				{Image: &brainbox.Image{MediaType: "image/png", Data: []byte{9, 9}}},
			}, nil
		})

	// With ToolImages on, the first image reaches the model as media and extra
	// images become text notes; user attachments stay in history across turns.
	h := start(t, brainbox.Config{Tools: tools}, Options{ToolImages: true},
		call(toolCall{"snap_1", "nt__snapshot", `{}`}),
		say("saw it"),
		say("still remember"))
	h.prompt(brainbox.Prompt{
		Text:        "look",
		Attachments: []wire.Attachment{{Name: "ref.png", MediaType: "image/png", Data: []byte{7, 8, 9}}},
	})
	frames, tc := h.turn(nil)
	if tc.Status != wire.StatusSuccess || tc.Text != "saw it" {
		t.Fatalf("turn 1 = %+v", tc)
	}
	// Completed tool frame stays text-only (no base64 image payload).
	completed := of[*wire.Tool](frames)[1]
	if !strings.Contains(completed.Result, "cap:snap_1") || !strings.Contains(completed.Result, "[image omitted: image/png, 6 bytes]") {
		t.Errorf("tool frame = %+v", completed)
	}
	req2, _ := h.model.request(t, 1)
	if !strings.Contains(req2, "cap:snap_1") || !strings.Contains(req2, "[additional image omitted: image/png, 2 bytes]") || !strings.Contains(req2, "iVBORwEC") {
		t.Errorf("second step request missed media or caption: %s", req2)
	}
	h.prompt(brainbox.Prompt{Text: "follow up"})
	h.turn(nil)
	req3, _ := h.model.request(t, 2)
	if !strings.Contains(req3, "ref.png") {
		t.Errorf("attachment dropped from multi-turn history: %s", req3)
	}

	// With ToolImages off (default), images are flattened to text placeholders.
	hFlat := start(t, brainbox.Config{Tools: tools}, Options{ToolImages: false},
		call(toolCall{"snap_2", "nt__snapshot", `{}`}),
		say("flat"))
	hFlat.prompt(brainbox.Prompt{Text: "look"})
	hFlat.turn(nil)
	flatReq, _ := hFlat.model.request(t, 1)
	if !strings.Contains(flatReq, "[image omitted: image/png, 6 bytes]") || strings.Contains(flatReq, "iVBORwEC") {
		t.Errorf("default ToolImages=false did not flatten image: %s", flatReq)
	}
}

func TestStartRefusals(t *testing.T) {
	colliding := brainbox.NewHostTools()
	nop := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
	_ = colliding.Register(wire.ToolSpec{Name: "a.b", Description: "d"}, nop)
	_ = colliding.Register(wire.ToolSpec{Name: "a__b", Description: "d"}, nop)

	model := &scriptModel{}
	cases := map[string]struct {
		opts Options
		cfg  brainbox.Config
		kind wire.ErrorKind
	}{
		"no model":        {Options{}, brainbox.Config{}, wire.ErrInternal},
		"resume":          {Options{Model: model}, brainbox.Config{Resume: "abc"}, wire.ErrUnsupported},
		"MCP servers":     {Options{Model: model}, brainbox.Config{MCPServers: []wire.MCPServer{{Name: "docs", Command: "/bin/x"}}}, wire.ErrUnsupported},
		"another model":   {Options{Model: model}, brainbox.Config{Model: "some-other-model"}, wire.ErrUnsupported},
		"colliding names": {Options{Model: model}, brainbox.Config{Tools: colliding}, wire.ErrUnsupported},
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
	// Naming the model the driver already has is fine.
	s, err := brainbox.Start(context.Background(), brainbox.Config{Launcher: brainbox.Direct(New(Options{Model: model})), Model: "test-model"})
	if err != nil {
		t.Fatalf("matching model name refused: %v", err)
	}
	_ = s.Close()
	if model.requests() != 0 {
		t.Error(fmt.Sprint("starting a session called the model ", model.requests(), " times"))
	}
}

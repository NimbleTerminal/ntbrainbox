// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// scriptHost is a Host whose answers each test sets.
type scriptHost struct {
	decide      func(*wire.ApprovalRequest) (*wire.ApprovalDecision, error)
	call        func(name string, args json.RawMessage) (json.RawMessage, error)
	callContent func(name string, args json.RawMessage) ([]wire.Content, error)
	log         []string
}

func (h *scriptHost) Emit(f wire.Frame) {
	if t, ok := f.(*wire.Tool); ok {
		h.log = append(h.log, fmt.Sprintf("%s %s %s host=%v args=%s result=%q err=%v", t.Phase, t.ID, t.Name, t.Host, string(t.Args), t.Result, t.IsError))
	}
}

func (h *scriptHost) Approve(_ context.Context, req *wire.ApprovalRequest) (*wire.ApprovalDecision, error) {
	h.log = append(h.log, fmt.Sprintf("approve %s %s call=%s title=%q args=%s", req.Turn, req.Tool, req.ToolCall, req.Title, string(req.Args)))
	return h.decide(req)
}

func (h *scriptHost) CallTool(ctx context.Context, turn, name string, args json.RawMessage) (json.RawMessage, error) {
	callID, _ := ToolCallFrom(ctx)
	if callID != "" {
		h.log = append(h.log, fmt.Sprintf("call %s %s %s", turn, name, string(args)))
	} else {
		h.log = append(h.log, fmt.Sprintf("call(nocallid) %s %s %s", turn, name, string(args)))
	}
	return h.call(name, args)
}

func (h *scriptHost) CallToolContent(ctx context.Context, turn, name string, args json.RawMessage) ([]wire.Content, error) {
	if h.callContent != nil {
		callID, _ := ToolCallFrom(ctx)
		h.log = append(h.log, fmt.Sprintf("call_content %s call=%s %s %s", turn, callID, name, string(args)))
		return h.callContent(name, args)
	}
	res, err := h.CallTool(ctx, turn, name, args)
	if err != nil {
		return nil, err
	}
	return []wire.Content{{Text: ResultText(res)}}, nil
}

var (
	readTool  = wire.ToolSpec{Name: "chart.visible_range", ReadOnly: true}
	writeTool = wire.ToolSpec{Name: "chart.zoom", Title: "Zoom chart"}
	ctx       = context.Background()
)

func allowWith(args string) func(*wire.ApprovalRequest) (*wire.ApprovalDecision, error) {
	return func(*wire.ApprovalRequest) (*wire.ApprovalDecision, error) {
		return &wire.ApprovalDecision{Decision: wire.DecisionAllowOnce, Args: json.RawMessage(args)}, nil
	}
}

func TestGateReadOnlyToolRunsWithoutAsking(t *testing.T) {
	h := &scriptHost{call: func(string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"from":"14:00"}`), nil
	}}
	g := &ToolGate{Host: h, Turn: "t1"}
	out, err := g.Call(ctx, readTool, "c1", nil)
	if err != nil || out.IsError || out.Text != `{"from":"14:00"}` {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
	want := []string{
		`started c1 chart.visible_range host=true args={} result="" err=false`,
		`call t1 chart.visible_range {}`,
		`completed c1 chart.visible_range host=true args= result="{\"from\":\"14:00\"}" err=false`,
	}
	if strings.Join(h.log, "\n") != strings.Join(want, "\n") {
		t.Errorf("host saw:\n%s\nwant:\n%s", strings.Join(h.log, "\n"), strings.Join(want, "\n"))
	}
}

func TestGateActionAsksFirst(t *testing.T) {
	h := &scriptHost{decide: allowWith(""), call: func(string, json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`"zoomed"`), nil }}
	g := &ToolGate{Host: h, Turn: "t1"}
	out, err := g.Call(ctx, writeTool, "c2", json.RawMessage(`{"from":"a","to":"b"}`))
	// A string result reaches the model unquoted.
	if err != nil || out.IsError || out.Text != "zoomed" {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
	order := []string{"started c2", `approve t1 chart.zoom call=c2 title="Zoom chart" args={"from":"a","to":"b"}`, `call t1 chart.zoom {"from":"a","to":"b"}`, "completed c2"}
	if len(h.log) != len(order) {
		t.Fatalf("host saw %d steps: %v", len(h.log), h.log)
	}
	for i, prefix := range order {
		if !strings.HasPrefix(h.log[i], prefix) {
			t.Errorf("step %d = %q, want it to start %q", i, h.log[i], prefix)
		}
	}
	if len(g.Denied()) != 0 {
		t.Errorf("denied = %v", g.Denied())
	}

	// The approver may change the arguments; the tool runs with those.
	h.log, h.decide = nil, allowWith(`{"from":"x","to":"y"}`)
	if _, err := g.Call(ctx, writeTool, "c3", json.RawMessage(`{"from":"a","to":"b"}`)); err != nil {
		t.Fatal(err)
	}
	if h.log[2] != `call t1 chart.zoom {"from":"x","to":"y"}` {
		t.Errorf("tool ran with %q, want the approver's arguments", h.log[2])
	}
}

func TestGateDenialAndFailureGoBackToTheModel(t *testing.T) {
	called := 0
	h := &scriptHost{call: func(string, json.RawMessage) (json.RawMessage, error) {
		called++
		return nil, &ToolError{Message: "from must be before to"}
	}}
	g := &ToolGate{Host: h, Turn: "t1"}

	h.decide = func(*wire.ApprovalRequest) (*wire.ApprovalDecision, error) {
		return &wire.ApprovalDecision{Decision: wire.DecisionDeny, Message: "not now"}, nil
	}
	out, err := g.Call(ctx, writeTool, "c1", nil)
	if err != nil || !out.IsError || out.Text != "not now" || called != 0 {
		t.Errorf("denied call: %+v, %v, handler ran %d times", out, err, called)
	}
	h.decide = func(*wire.ApprovalRequest) (*wire.ApprovalDecision, error) {
		return &wire.ApprovalDecision{Decision: wire.DecisionDeny}, nil
	}
	if out, _ := g.Call(ctx, writeTool, "c2", nil); out.Text == "" || !out.IsError {
		t.Errorf("a denial with no reason gave the model %+v", out)
	}
	if got := g.Denied(); len(got) != 2 || got[0] != "c1" || got[1] != "c2" {
		t.Errorf("denied = %v", got)
	}

	h.decide = allowWith("")
	out, err = g.Call(ctx, writeTool, "c3", nil)
	if err != nil || !out.IsError || out.Text != "from must be before to" {
		t.Errorf("failed tool: %+v, %v", out, err)
	}
	if len(g.Denied()) != 2 {
		t.Error("a tool that failed was counted as denied")
	}

	// Arguments that are not JSON never reach approval or the tool.
	h.log = nil
	out, err = g.Call(ctx, writeTool, "c4", json.RawMessage(`{broken`))
	if err != nil || !out.IsError || len(h.log) != 0 {
		t.Errorf("malformed arguments: %+v, %v, host saw %v", out, err, h.log)
	}
}

func TestGateStopsTheTurnOnlyWhenItMust(t *testing.T) {
	g := &ToolGate{Turn: "t1"}
	// A withdrawn approval and a lost host end the turn: those are errors.
	h := &scriptHost{decide: func(*wire.ApprovalRequest) (*wire.ApprovalDecision, error) { return nil, context.Canceled }}
	g.Host = h
	if _, err := g.Call(ctx, writeTool, "c1", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("withdrawn approval: err = %v", err)
	}
	if last := h.log[len(h.log)-1]; !strings.HasPrefix(last, "completed c1") || !strings.HasSuffix(last, "err=true") {
		t.Errorf("a call that was started was never reported finished: %v", h.log)
	}
	h = &scriptHost{call: func(string, json.RawMessage) (json.RawMessage, error) { return nil, ErrHostGone }}
	g.Host = h
	if _, err := g.Call(ctx, readTool, "c2", nil); !errors.Is(err, ErrHostGone) {
		t.Errorf("host gone: err = %v", err)
	}
	if last := h.log[len(h.log)-1]; !strings.HasPrefix(last, "completed c2") {
		t.Errorf("a call that was started was never reported finished: %v", h.log)
	}
}

func TestGateMakesUpCallIDs(t *testing.T) {
	h := &scriptHost{call: func(string, json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`1`), nil }}
	g := &ToolGate{Host: h, Turn: "t1"}
	_, _ = g.Call(ctx, readTool, "", nil)
	_, _ = g.Call(ctx, readTool, "", nil)
	if !strings.HasPrefix(h.log[0], "started call_1 ") || !strings.HasPrefix(h.log[3], "started call_2 ") {
		t.Errorf("made-up ids: %q, %q", h.log[0], h.log[3])
	}
}

func TestModelToolNames(t *testing.T) {
	got, err := ModelToolNames([]wire.ToolSpec{{Name: "chart.zoom"}, {Name: "nt.context_items"}, {Name: "ping"}})
	if err != nil || got["chart.zoom"] != "chart__zoom" || got["nt.context_items"] != "nt__context_items" || got["ping"] != "ping" {
		t.Errorf("names = %v, %v", got, err)
	}
	if _, err := ModelToolNames([]wire.ToolSpec{{Name: "a.b"}, {Name: "a__b"}}); err == nil {
		t.Error("two tools with the same model name were accepted")
	}
	for _, bad := range []string{"", "has space", "ümlaut", strings.Repeat("x", 65)} {
		if _, err := ModelToolNames([]wire.ToolSpec{{Name: bad}}); err == nil {
			t.Errorf("name %q was accepted", bad)
		}
	}
}

func TestGateCallContentPreservesImagesAndFlattensLog(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G'}
	h := &scriptHost{
		callContent: func(string, json.RawMessage) ([]wire.Content, error) {
			return []wire.Content{{Text: "caption"}, {Image: &wire.Image{MediaType: "image/png", Data: png}}}, nil
		},
	}
	g := &ToolGate{Host: h, Turn: "t9"}
	out, err := g.CallContent(ctx, readTool, "img_1", nil)
	if err != nil || out.IsError || len(out.Content) != 2 || out.Content[1].Image == nil {
		t.Fatalf("CallContent = %+v, %v", out, err)
	}
	wantText := "caption\n[image omitted: image/png, 4 bytes]"
	if out.Text != wantText {
		t.Errorf("out.Text = %q, want %q", out.Text, wantText)
	}
	if !strings.Contains(h.log[1], "call=img_1") || !strings.Contains(h.log[2], `result="caption\n[image omitted: image/png, 4 bytes]"`) {
		t.Errorf("host log = %v", h.log)
	}
}

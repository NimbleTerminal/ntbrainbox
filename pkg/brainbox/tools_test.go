// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

var testPNG = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0xff, 0x7f}

func imageTools(t *testing.T) *HostTools {
	t.Helper()
	tools := NewHostTools()
	reg := func(name string, h ToolHandler) {
		t.Helper()
		must(t, tools.Register(wire.ToolSpec{Name: name, Description: "d", ReadOnly: true}, h))
	}
	reg("view.snapshot", func(context.Context, json.RawMessage) (any, error) {
		return []Content{{Text: "the view"}, {Image: &Image{MediaType: "image/png", Data: testPNG}}}, nil
	})
	reg("view.bare", func(context.Context, json.RawMessage) (any, error) {
		return Image{MediaType: "image/png", Data: testPNG}, nil
	})
	reg("view.ptr", func(context.Context, json.RawMessage) (any, error) {
		return &Image{MediaType: "image/png", Data: testPNG}, nil
	})
	reg("view.one", func(context.Context, json.RawMessage) (any, error) {
		return Content{Text: "just text"}, nil
	})
	reg("view.json", func(context.Context, json.RawMessage) (any, error) {
		return map[string]int{"n": 1}, nil
	})
	reg("view.notimage", func(context.Context, json.RawMessage) (any, error) {
		return Image{MediaType: "text/plain", Data: []byte("x")}, nil
	})
	reg("view.nodata", func(context.Context, json.RawMessage) (any, error) {
		return []Content{{Image: &Image{MediaType: "image/png"}}}, nil
	})
	reg("view.empty", func(context.Context, json.RawMessage) (any, error) { return []Content{}, nil })
	reg("view.emptyblock", func(context.Context, json.RawMessage) (any, error) { return []Content{{}}, nil })
	reg("view.nilimage", func(context.Context, json.RawMessage) (any, error) { return (*Image)(nil), nil })
	return tools
}

func TestCallContentReturnsImages(t *testing.T) {
	tools := imageTools(t)
	ctx := context.Background()

	r, err := tools.CallContent(ctx, "view.snapshot", nil)
	must(t, err)
	if r.JSON != nil || len(r.Content) != 2 || r.Content[0].Text != "the view" ||
		r.Content[1].Image == nil || r.Content[1].Image.MediaType != "image/png" || !bytes.Equal(r.Content[1].Image.Data, testPNG) {
		t.Fatalf("snapshot = %+v", r)
	}
	for _, name := range []string{"view.bare", "view.ptr"} {
		r, err := tools.CallContent(ctx, name, nil)
		must(t, err)
		if len(r.Content) != 1 || r.Content[0].Image == nil || !bytes.Equal(r.Content[0].Image.Data, testPNG) {
			t.Errorf("%s = %+v", name, r)
		}
	}

	// An ordinary tool is unchanged: JSON, no content.
	r, err = tools.CallContent(ctx, "view.json", nil)
	must(t, err)
	if string(r.JSON) != `{"n":1}` || r.Content != nil {
		t.Errorf("json tool = %+v", r)
	}

	// Call flattens content for a caller that only reads JSON.
	b, err := tools.Call(ctx, "view.snapshot", nil)
	must(t, err)
	if want := `"the view\n[image omitted: image/png, 11 bytes]"`; string(b) != want {
		t.Errorf("Call = %s, want %s", b, want)
	}
	if b, err := tools.Call(ctx, "view.json", nil); err != nil || string(b) != `{"n":1}` {
		t.Errorf("Call(json) = %s, %v", b, err)
	}
}

func TestCallContentRefusesBadContent(t *testing.T) {
	tools := imageTools(t)
	for _, name := range []string{"view.notimage", "view.nodata", "view.empty", "view.emptyblock", "view.nilimage"} {
		_, err := tools.CallContent(context.Background(), name, nil)
		if !errors.Is(err, errToolCall) {
			t.Errorf("%s: err = %v, want a tool call error", name, err)
		}
	}
}

func TestRegisterFuncCanReturnAnImage(t *testing.T) {
	tools := NewHostTools()
	type args struct {
		Width int `json:"width"`
	}
	must(t, RegisterFunc(tools, wire.ToolSpec{Name: "view.snapshot", Description: "d", ReadOnly: true},
		func(_ context.Context, a args) (any, error) {
			return []Content{{Text: strings.Repeat("w", a.Width)}, {Image: &Image{MediaType: "image/png", Data: testPNG}}}, nil
		}))
	r, err := tools.CallContent(context.Background(), "view.snapshot", json.RawMessage(`{"width":3}`))
	must(t, err)
	if len(r.Content) != 2 || r.Content[0].Text != "www" {
		t.Errorf("result = %+v", r)
	}
}

// A host tool's image crosses the wire intact, and a driver that cannot show
// images still gets the text and a placeholder.
func TestHostToolImageReachesTheDriver(t *testing.T) {
	var got, flat, plain []wire.Content
	var flatJSON json.RawMessage
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		var err error
		got, err = host.CallToolContent(ctx, p.Turn, "view.snapshot", nil)
		must(t, err)
		flatJSON, err = host.CallTool(ctx, p.Turn, "view.snapshot", nil)
		must(t, err)
		plain, err = host.CallToolContent(ctx, p.Turn, "view.json", nil)
		must(t, err)
		flat, err = host.CallToolContent(ctx, p.Turn, "view.bare", nil)
		must(t, err)
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Tools: imageTools(t)})
	_, err := s.Prompt(context.Background(), Prompt{Text: "go"})
	must(t, err)
	nextOf[*wire.TurnComplete](t, s)

	if len(got) != 2 || got[0].Text != "the view" || got[1].Image == nil ||
		got[1].Image.MediaType != "image/png" || !bytes.Equal(got[1].Image.Data, testPNG) {
		t.Errorf("CallToolContent = %+v", got)
	}
	if want := `"the view\n[image omitted: image/png, 11 bytes]"`; string(flatJSON) != want {
		t.Errorf("CallTool = %s, want %s", flatJSON, want)
	}
	if len(plain) != 1 || plain[0].Text != `{"n":1}` || plain[0].Image != nil {
		t.Errorf("JSON result as content = %+v", plain)
	}
	if len(flat) != 1 || flat[0].Image == nil || !bytes.Equal(flat[0].Image.Data, testPNG) {
		t.Errorf("bare image = %+v", flat)
	}
}

func TestAuditLogRecordsImagesAsSizes(t *testing.T) {
	var buf bytes.Buffer
	log := NewAuditLog(&syncWriter{w: &buf}, AuditOptions{Content: true})
	log.Frame(ToWorker, &wire.HostToolResponse{ID: "h1", Content: []wire.Content{{Text: "the view"}, {Image: &wire.Image{MediaType: "image/png", Data: testPNG}}}})
	_, rec := auditTypes(t, buf.Bytes())
	r := rec["host_tool_response"]
	if r["result"] != "the view\n[image omitted: image/png, 11 bytes]" || r["result_bytes"] != float64(8+11) {
		t.Errorf("record = %v", r)
	}
	if strings.Contains(buf.String(), "iVBOR") {
		t.Errorf("the audit log holds image data:\n%s", buf.String())
	}
}

func TestCallInfoAndDecisionBasisPropagate(t *testing.T) {
	var seen CallInfo
	tools := NewHostTools()
	must(t, tools.Register(wire.ToolSpec{Name: "chart.zoom", Title: "Zoom", Description: "d"},
		func(ctx context.Context, _ json.RawMessage) (any, error) {
			seen, _ = CallFrom(ctx)
			return []Content{{Text: "zoomed view"}, {Image: &Image{MediaType: "image/png", Data: testPNG}}}, nil
		}))

	var buf bytes.Buffer
	log := NewAuditLog(&syncWriter{w: &buf}, AuditOptions{Content: true})
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		gate := &worker.ToolGate{Host: host, Turn: p.Turn}
		spec, _ := tools.Lookup("chart.zoom")
		out, err := gate.CallContent(ctx, spec, "call_42", json.RawMessage(`{}`))
		if err != nil || out.IsError {
			return &wire.TurnComplete{Status: wire.StatusError, Error: "call failed"}
		}
		return &wire.TurnComplete{Text: out.Text}
	}}
	s := start(t, d, Config{
		Tools:    tools,
		Observer: log,
		Approve: func(_ context.Context, req *wire.ApprovalRequest) wire.ApprovalDecision {
			return wire.ApprovalDecision{
				Decision: wire.DecisionAllowOnce,
				Basis:    wire.BasisTrust,
				Subject:  "zoom to spike (" + req.ToolCall + ")",
			}
		},
	})
	turn := prompt(t, s, "zoom")
	tc := nextOf[*wire.TurnComplete](t, s)
	if tc.Status != wire.StatusSuccess {
		t.Fatalf("turn = %+v", tc)
	}
	if seen.ToolCall != "call_42" || seen.Turn != turn {
		t.Errorf("handler saw CallInfo %+v, want call_42 and turn %q", seen, turn)
	}
	if st := s.Stats(); st.ApprovalsAllowed != 1 || st.ApprovalsAuto != 1 {
		t.Errorf("stats = %+v, want ApprovalsAuto=1 for BasisTrust", st)
	}
	_, rec := auditTypes(t, buf.Bytes())
	if r := rec["host_tool_request"]; r["tool_call"] != "call_42" {
		t.Errorf("host_tool_request audit = %v", r)
	}
	if r := rec["approval_decision"]; r["basis"] != "trust" || r["subject"] != "zoom to spike (call_42)" {
		t.Errorf("approval_decision audit = %v", r)
	}

	// ToolGrant also attaches CallInfo and records ContentText on completed tool frames.
	var grantCall CallInfo
	must(t, tools.Register(wire.ToolSpec{Name: "view.snap", Description: "d", ReadOnly: true},
		func(ctx context.Context, _ json.RawMessage) (any, error) {
			grantCall, _ = CallFrom(ctx)
			return []Content{{Text: "snap caption"}, {Image: &Image{MediaType: "image/png", Data: testPNG}}}, nil
		}))
	var grantBuf bytes.Buffer
	grantLog := NewAuditLog(&syncWriter{w: &grantBuf}, AuditOptions{Content: true})
	g, err := NewToolGrant(tools, []string{"view.snap"}, nil, grantLog)
	must(t, err)
	defer g.Close()
	res, err := g.Call(context.Background(), "view.snap", json.RawMessage(`{}`))
	must(t, err)
	if len(res.Content) != 2 || grantCall.ToolCall == "" {
		t.Errorf("grant result = %+v, CallInfo = %+v", res, grantCall)
	}
	if !strings.Contains(grantBuf.String(), "snap caption\\n[image omitted: image/png, 11 bytes]") {
		t.Errorf("grant audit log missed ContentText:\n%s", grantBuf.String())
	}
}

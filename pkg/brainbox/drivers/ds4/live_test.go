// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build live

package ds4

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	ds4go "github.com/NimbleMarkets/ds4go"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// This runs a real model through the driver. It loads tens of gigabytes and
// takes the GPU, so it is opt-in:
//
//	NTB_DS4_LIB=/path/to/libds4.so go test -tags live -run Live -v -timeout 30m .
//
// NTB_DS4_MODEL picks the model file; empty means ds4go's default model.

func liveEngine(t *testing.T) *ds4go.Engine {
	t.Helper()
	libPath := os.Getenv("NTB_DS4_LIB")
	if libPath == "" {
		t.Skip("set NTB_DS4_LIB to the libds4 shared library to run against a real model")
	}
	model := os.Getenv("NTB_DS4_MODEL")
	if model == "" {
		model = ds4go.DefaultModelPath()
	}
	lib, err := ds4go.Load(libPath)
	if err != nil {
		t.Fatalf("load %s: %v", libPath, err)
	}
	ds4go.SetDefaultLibrary(lib)
	const ctx = 8192
	began := time.Now()
	engine, err := lib.NewEngine(ds4go.EngineOptions{
		ModelPath:        model,
		Backend:          ds4go.DetectLibraryBackend(lib),
		ContextSize:      ctx,
		PlacementCtxHint: ctx,
	})
	if err != nil {
		t.Fatalf("open engine on %s: %v", model, ds4go.EnrichEngineOpenError(err))
	}
	t.Logf("engine open in %s: model %q", time.Since(began).Round(time.Millisecond), engine.ModelName())
	t.Cleanup(engine.Close)
	return engine
}

func TestLiveRealModelUsesAHostTool(t *testing.T) {
	engine := liveEngine(t)

	var mu sync.Mutex
	var zoomed []string
	tools := brainbox.NewHostTools()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(tools.Register(wire.ToolSpec{Name: "chart.visible_range", Description: "Return the time range the chart currently shows.", ReadOnly: true},
		func(context.Context, json.RawMessage) (any, error) {
			return map[string]string{"from": "2026-11-15T14:00:00Z", "to": "2026-11-15T15:00:00Z"}, nil
		}))
	must(tools.Register(wire.ToolSpec{Name: "chart.zoom", Title: "Zoom chart", Description: "Zoom the chart to a time range.",
		InputSchema: json.RawMessage(`{"type":"object","required":["from","to"],"properties":{"from":{"type":"string","description":"start time, RFC 3339"},"to":{"type":"string","description":"end time, RFC 3339"}}}`)},
		func(_ context.Context, args json.RawMessage) (any, error) {
			mu.Lock()
			zoomed = append(zoomed, string(args))
			mu.Unlock()
			return "zoomed", nil
		}))

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher: brainbox.Direct(New(Options{
			Engine:      engine,
			ContextSize: 8192,
			ThinkMode:   ds4go.ThinkNone,
			Generate:    ds4go.GenerateOptions{MaxTokens: 512},
		})),
		Tools:        tools,
		SystemPrompt: "You are an assistant inside a charting app. Use the tools to act on the chart.",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer s.Close()
	t.Logf("ready: %+v", s.Ready())

	began := time.Now()
	turn, err := s.Prompt(context.Background(), brainbox.Prompt{
		Text: "First read the chart's visible range. Then zoom the chart to from 2026-11-15T14:30:00Z to 2026-11-15T14:35:00Z. Then reply with the single word: done"})
	must(err)
	var seq []string
	var trace []string
	var text strings.Builder
	deltas := 0
	deadline := time.After(10 * time.Minute)
	for {
		var f wire.Frame
		select {
		case f = <-s.Events():
		case <-deadline:
			t.Fatalf("timed out; saw %v", seq)
		}
		if b, err := wire.Encode(f); err == nil {
			trace = append(trace, strings.TrimSpace(string(b)))
		}
		switch f := f.(type) {
		case *wire.TextDelta:
			deltas++
			text.WriteString(f.Text)
		case *wire.Tool:
			seq = append(seq, f.Phase+" "+f.Name)
		case *wire.ApprovalRequest:
			seq = append(seq, "approval "+f.Tool)
			must(s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}))
		case *wire.Error:
			t.Errorf("error frame: %+v", f)
		case *brainbox.Exit:
			t.Fatalf("worker exited: %+v", f)
		case *wire.TurnComplete:
			t.Logf("turn took %s; %d text deltas; sequence: %v", time.Since(began).Round(time.Millisecond), deltas, seq)
			t.Logf("final text: %q", f.Text)
			if f.Turn != turn || f.Status != wire.StatusSuccess {
				t.Errorf("turn = %+v", f)
			}
			want := "started chart.visible_range, completed chart.visible_range, started chart.zoom, approval chart.zoom, completed chart.zoom"
			if got := strings.Join(seq, ", "); got != want {
				t.Errorf("sequence = %s\nwant       %s", got, want)
			}
			mu.Lock()
			if len(zoomed) != 1 || !strings.Contains(zoomed[0], "14:30:00") || !strings.Contains(zoomed[0], "14:35:00") {
				t.Errorf("zoom handler calls = %v", zoomed)
			}
			mu.Unlock()
			if !strings.Contains(strings.ToLower(f.Text), "done") {
				t.Errorf("final text %q does not say done", f.Text)
			}
			if deltas == 0 {
				t.Error("no text was streamed")
			}
			if t.Failed() {
				t.Logf("frame trace:\n%s", strings.Join(trace, "\n"))
			}
			return
		}
	}
}

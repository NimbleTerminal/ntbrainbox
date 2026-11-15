// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build live

package claude_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/claude"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// These tests run the real CLI on the user's own login and cost a little
// usage. Run them with: go test -tags live ./drivers/claude -run Live -v

type zoomArgs struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func liveSession(t *testing.T, zoomed *[]zoomArgs, mu *sync.Mutex, resume string) *brainbox.Session {
	t.Helper()
	tools := brainbox.NewHostTools()
	if err := tools.Register(wire.ToolSpec{Name: "chart.visible_range", Description: "Return the visible time range of the chart.", ReadOnly: true},
		func(context.Context, json.RawMessage) (any, error) {
			return map[string]string{"from": "2026-11-15T14:00:00Z", "to": "2026-11-15T15:00:00Z"}, nil
		}); err != nil {
		t.Fatal(err)
	}
	if err := brainbox.RegisterFunc(tools, wire.ToolSpec{Name: "chart.zoom", Title: "Zoom chart", Description: "Zoom the chart to a time range."},
		func(_ context.Context, a zoomArgs) (any, error) {
			mu.Lock()
			*zoomed = append(*zoomed, a)
			mu.Unlock()
			return map[string]bool{"ok": true}, nil
		}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher:  brainbox.Direct(claude.New(claude.Options{})),
		Workspace: t.TempDir(),
		Model:     "haiku",
		Tools:     tools,
		Resume:    resume,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestLiveToolsAndApproval(t *testing.T) {
	var zoomed []zoomArgs
	var mu sync.Mutex
	s := liveSession(t, &zoomed, &mu, "")
	t.Logf("ready: %+v", s.Ready())

	turn, err := s.Prompt(context.Background(), brainbox.Prompt{
		Text: "Read the chart's visible range, then zoom the chart to from=2026-11-15T14:30:00Z to=2026-11-15T14:35:00Z. Then reply with exactly: done"})
	if err != nil {
		t.Fatal(err)
	}
	var log []string
	var trace []string // every frame, shown only if the test fails
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("full frame trace (%d frames):\n%s", len(trace), strings.Join(trace, "\n"))
		}
	})
	var text strings.Builder
	approvals := 0
	deadline := time.After(2 * time.Minute)
	for {
		var f wire.Frame
		select {
		case f = <-s.Events():
		case <-deadline:
			t.Fatalf("timed out; saw: %v", log)
		}
		if b, err := wire.Encode(f); err == nil {
			trace = append(trace, strings.TrimSpace(string(b)))
		} else {
			trace = append(trace, fmt.Sprintf("%#v", f))
		}
		switch f := f.(type) {
		case *wire.TextDelta:
			text.WriteString(f.Text)
		case *wire.Tool:
			log = append(log, f.Phase+" "+f.Name)
			if !f.Host {
				t.Errorf("tool %s was not reported as a host tool", f.Name)
			}
		case *wire.ApprovalRequest:
			approvals++
			log = append(log, "approval "+f.Tool)
			if f.Tool != "chart.zoom" || !f.Host || f.Title != "Zoom chart" {
				t.Errorf("approval request = %+v", f)
			}
			if err := s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}); err != nil {
				t.Fatal(err)
			}
		case *wire.Error:
			t.Errorf("error frame: %+v", f)
		case *brainbox.Exit:
			t.Fatalf("worker exited: %+v; saw %v", f, log)
		case *wire.TurnComplete:
			t.Logf("events: %v", log)
			t.Logf("complete: status=%s text=%q cost=$%.5f usage=%+v", f.Status, f.Text, f.CostUSD, f.Usage)
			if f.Turn != turn || f.Status != wire.StatusSuccess {
				t.Fatalf("turn complete = %+v", f)
			}
			if got := strings.Join(log, ", "); got != "started chart.visible_range, completed chart.visible_range, started chart.zoom, approval chart.zoom, completed chart.zoom" {
				t.Errorf("event sequence = %s", got)
			}
			if approvals != 1 {
				t.Errorf("%d approval requests; the read-only tool must not ask and the other must", approvals)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(zoomed) != 1 || zoomed[0].From != "2026-11-15T14:30:00Z" || zoomed[0].To != "2026-11-15T14:35:00Z" {
				t.Errorf("zoom handler calls = %+v", zoomed)
			}
			if !strings.Contains(strings.ToLower(text.String()), "done") || text.String() != f.Text {
				t.Errorf("streamed text %q, final text %q", text.String(), f.Text)
			}
			return
		}
	}
}

// Every access category maps onto tool names that the installed CLI really
// has. If a CLI update renames one, the driver reports it and this fails.
func TestLiveAccessCategoriesExist(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher:  brainbox.Direct(claude.New(claude.Options{})),
		Workspace: t.TempDir(),
		Model:     "haiku",
		Access:    wire.AllAccess,
		// Asking for tools is not using them: this turn calls none.
		Budget: brainbox.Budget{MaxToolCallsPerTurn: 1},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer s.Close()
	// Everything but subagents, which this driver does not enable yet.
	want := []wire.Access{wire.AccessReadFiles, wire.AccessWriteFiles, wire.AccessRunCommands, wire.AccessFetch, wire.AccessWebSearch}
	if got := s.Ready().Access; !slices.Equal(got, want) {
		t.Errorf("enabled access = %v, want %v", got, want)
	}
	if _, err := s.Prompt(context.Background(), brainbox.Prompt{Text: "Reply with exactly: ok. Do not use any tools."}); err != nil {
		t.Fatal(err)
	}
	for f := range s.Events() {
		switch f := f.(type) {
		case *wire.Error:
			t.Errorf("error frame: %+v", f)
		case *wire.Tool:
			t.Errorf("unexpected tool call: %+v", f)
		case *wire.TurnComplete:
			if f.Status != wire.StatusSuccess {
				t.Errorf("turn = %+v", f)
			}
			return
		}
	}
}

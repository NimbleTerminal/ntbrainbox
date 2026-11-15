// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

//go:build live

package ntbrainbox

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntconfine"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// A real model, running on the GPU, inside the sandbox. Opt-in: it loads
// tens of gigabytes.
//
//	NTB_DS4_WORKER=/path/to/ntbrainbox-ds4-worker NTB_DS4_LIB=/path/to/libds4.so \
//	NTB_DS4_MODEL=/path/to/model.gguf NTB_BOX_READ=/extra/lib/dir:/etc/ld.so.cache \
//	go test -tags live -run LiveConfinedDS4 -v -timeout 30m .
//
// NTB_BOX_READ lists extra paths the box may read, such as the GPU vendor's
// library directory. NTB_BOX_WRITE lists files it may write, such as a lock
// file the engine keeps in a fixed place.
func TestLiveConfinedDS4(t *testing.T) {
	workerBin, lib, model := os.Getenv("NTB_DS4_WORKER"), os.Getenv("NTB_DS4_LIB"), os.Getenv("NTB_DS4_MODEL")
	if workerBin == "" || lib == "" || model == "" {
		t.Skip("set NTB_DS4_WORKER, NTB_DS4_LIB and NTB_DS4_MODEL to run a real model in the box")
	}
	sup := ntconfine.Probe()
	if !sup.Available || !sup.GPU {
		t.Skipf("this system cannot give a confined worker the GPU (%s)", sup.Detail)
	}
	read := []string{filepath.Dir(lib), model}
	for _, p := range strings.Split(os.Getenv("NTB_BOX_READ"), ":") {
		if p != "" {
			read = append(read, p)
		}
	}

	var write []string
	for _, p := range strings.Split(os.Getenv("NTB_BOX_WRITE"), ":") {
		if p != "" {
			write = append(write, p)
		}
	}

	var mu sync.Mutex
	var zoomed []string
	tools := brainbox.NewHostTools()
	must(t, tools.Register(wire.ToolSpec{Name: "chart.visible_range", Description: "Return the time range the chart currently shows.", ReadOnly: true},
		func(context.Context, json.RawMessage) (any, error) {
			return map[string]string{"from": "2026-11-15T14:00:00Z", "to": "2026-11-15T15:00:00Z"}, nil
		}))
	must(t, tools.Register(wire.ToolSpec{Name: "chart.zoom", Title: "Zoom chart", Description: "Zoom the chart to a time range.",
		InputSchema: json.RawMessage(`{"type":"object","required":["from","to"],"properties":{"from":{"type":"string","description":"start time, RFC 3339"},"to":{"type":"string","description":"end time, RFC 3339"}}}`)},
		func(_ context.Context, args json.RawMessage) (any, error) {
			mu.Lock()
			zoomed = append(zoomed, string(args))
			mu.Unlock()
			return "zoomed", nil
		}))

	exe, _ := os.Executable()
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher: Confined(BoxOptions{
			WorkerPath: workerBin,
			WorkerArgs: []string{"-lib", lib, "-model", model, "-ctx", "8192", "-max-tokens", "512", "-no-run-lock"},
			StagePath:  exe,
			GPU:        true,
			ReadPaths:  read,
			WritePaths: write,
			// A model runtime maps far more address space than it uses.
			MaxAddressSpace: 1 << 46,
		}),
		Tools:        tools,
		SystemPrompt: "You are an assistant inside a charting app. Use the tools to act on the chart.",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer s.Close()
	t.Logf("boxed worker ready in %s: %+v", time.Since(began).Round(time.Millisecond), s.Ready())
	if s.Ready().Harness != "ds4" {
		t.Fatalf("ready = %+v", s.Ready())
	}

	began = time.Now()
	_, err = s.Prompt(context.Background(), brainbox.Prompt{
		Text: "First read the chart's visible range. Then zoom the chart to from 2026-11-15T14:30:00Z to 2026-11-15T14:35:00Z. Then reply with the single word: done"})
	must(t, err)
	var seq []string
	deadline := time.After(10 * time.Minute)
	for {
		var f wire.Frame
		select {
		case f = <-s.Events():
		case <-deadline:
			t.Fatalf("timed out; saw %v", seq)
		}
		switch f := f.(type) {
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
			t.Logf("turn took %s; sequence %v; final text %q", time.Since(began).Round(time.Millisecond), seq, f.Text)
			if f.Status != wire.StatusSuccess || !strings.Contains(strings.ToLower(f.Text), "done") {
				t.Errorf("turn = %+v", f)
			}
			want := "started chart.visible_range, completed chart.visible_range, started chart.zoom, approval chart.zoom, completed chart.zoom"
			if got := strings.Join(seq, ", "); got != want {
				t.Errorf("sequence = %s", got)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(zoomed) != 1 || !strings.Contains(zoomed[0], "14:30:00") {
				t.Errorf("zoom handler calls = %v", zoomed)
			}
			return
		}
	}
}

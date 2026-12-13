// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

// One DirectFunc launcher serves session after session, each with a driver
// of its own, including sessions started at the same time.
func TestDirectFuncLaunchesANewDriverEachTime(t *testing.T) {
	var made atomic.Int32
	var mu sync.Mutex
	var drivers []*fakeDriver
	l := DirectFunc(func() worker.Driver {
		made.Add(1)
		d := &fakeDriver{}
		mu.Lock()
		drivers = append(drivers, d)
		mu.Unlock()
		return d
	})
	if l.Topology() != wire.TopologyDirect {
		t.Errorf("topology = %q", l.Topology())
	}

	ask := func() {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		s, err := Start(ctx, Config{Launcher: l})
		if err != nil {
			t.Errorf("Start: %v", err)
			return
		}
		tc, err := s.Ask(ctx, Prompt{Text: "hi"})
		if err != nil || tc.Text != "ok" {
			t.Errorf("Ask = %+v, %v", tc, err)
		}
		if err := s.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}
	ask() // a session, closed
	ask() // and another from the same launcher, as after /new
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(ask)
	}
	wg.Wait()

	if made.Load() != 6 || len(drivers) != 6 {
		t.Fatalf("%d drivers made for 6 sessions", made.Load())
	}
	for i, d := range drivers {
		if d.started.Load() != 1 || d.closed.Load() != 1 {
			t.Errorf("driver %d: started %d times, closed %d times", i, d.started.Load(), d.closed.Load())
		}
	}
}

func TestDirectFuncRefusesNoDriver(t *testing.T) {
	for name, l := range map[string]Launcher{
		"nil function": DirectFunc(nil),
		"nil driver":   DirectFunc(func() worker.Driver { return nil }),
	} {
		if _, err := Start(context.Background(), Config{Launcher: l}); err == nil {
			t.Errorf("%s: Start succeeded", name)
		}
	}
}

// A Direct launcher holds one driver, and a driver serves one session. A
// second launch is refused instead of restarting a closed driver.
func TestDirectLaunchesOnce(t *testing.T) {
	d := &fakeDriver{}
	l := Direct(d)
	s, err := Start(context.Background(), Config{Launcher: l})
	must(t, err)
	must(t, s.Close())
	_, err = Start(context.Background(), Config{Launcher: l})
	if err == nil || !strings.Contains(err.Error(), "DirectFunc") {
		t.Fatalf("second Start = %v, want an error naming DirectFunc", err)
	}
	if d.started.Load() != 1 {
		t.Errorf("the driver was started %d times", d.started.Load())
	}
}

// RedactArgs sees every place a tool's arguments are recorded, by tool
// name, and what it returns is what the log holds and what the chain covers.
func TestAuditLogRedactsArgs(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	seen := map[string]int{}
	log := NewAuditLog(&syncWriter{w: &buf}, AuditOptions{
		RedactArgs: func(tool string, args json.RawMessage) json.RawMessage {
			mu.Lock()
			seen[tool]++
			mu.Unlock()
			switch tool {
			case "vault.read":
				return json.RawMessage(`{"redacted":true}`)
			case "vault.drop":
				return nil
			case "vault.bad":
				return json.RawMessage(`{not json`)
			}
			return args
		},
	})
	secret := json.RawMessage(`{"key":"SECRET-ARG"}`)
	plain := json.RawMessage(`{"from":"14:30"}`)

	log.Frame(FromWorker, &wire.Tool{Turn: "t1", ID: "c1", Name: "vault.read", Host: true, Phase: wire.ToolStarted, Args: secret})
	log.Frame(FromWorker, &wire.HostToolRequest{ID: "h1", Turn: "t1", Name: "vault.read", Args: secret})
	log.Frame(FromWorker, &wire.ApprovalRequest{ID: "a1", Turn: "t1", Tool: "vault.read", Host: true, Args: secret})
	log.Frame(ToWorker, &wire.ApprovalDecision{ID: "a1", Decision: wire.DecisionAllowOnce, Args: secret})
	log.Frame(FromWorker, &wire.HostToolRequest{ID: "h2", Turn: "t1", Name: "vault.drop", Args: secret})
	log.Frame(FromWorker, &wire.HostToolRequest{ID: "h3", Turn: "t1", Name: "vault.bad", Args: secret})
	log.Frame(FromWorker, &wire.HostToolRequest{ID: "h4", Turn: "t1", Name: "chart.zoom", Args: plain})
	// A request that was withdrawn is forgotten, so a late decision for it
	// is redacted under no tool name.
	log.Frame(FromWorker, &wire.ApprovalRequest{ID: "a2", Turn: "t1", Tool: "vault.drop", Host: true, Args: secret})
	log.Frame(ToWorker, &wire.ApprovalCancel{ID: "a2"})
	must(t, log.Err())

	out := buf.String()
	if strings.Contains(out, "SECRET-ARG") {
		t.Errorf("a redacted argument was recorded:\n%s", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 9 {
		t.Fatalf("%d records, want 9:\n%s", len(lines), out)
	}
	data := func(i int) map[string]any {
		var rec struct{ Data map[string]any }
		must(t, json.Unmarshal([]byte(lines[i]), &rec))
		return rec.Data
	}
	for i, key := range map[int]string{0: "args", 1: "args", 2: "args", 3: "changed_args"} {
		if got, _ := json.Marshal(data(i)[key]); string(got) != `{"redacted":true}` {
			t.Errorf("record %d %s = %s", i+1, key, got)
		}
	}
	for _, i := range []int{4, 5, 7} {
		if _, ok := data(i)["args"]; ok {
			t.Errorf("record %d kept arguments that were dropped or not JSON: %v", i+1, data(i))
		}
	}
	if got, _ := json.Marshal(data(6)["args"]); string(got) != string(plain) {
		t.Errorf("unredacted args = %s", got)
	}
	if seen["vault.read"] != 4 || seen["vault.drop"] != 2 || seen["chart.zoom"] != 1 {
		t.Errorf("RedactArgs calls by tool = %v", seen)
	}
	if n := len(log.asked); n != 0 {
		t.Errorf("%d approval requests still remembered", n)
	}
	n, head, err := VerifyAuditLog(strings.NewReader(out))
	wantN, wantHead := log.Head()
	if err != nil || n != wantN || head != wantHead {
		t.Errorf("VerifyAuditLog = %d, %q, %v; Head = %d, %q", n, head, err, wantN, wantHead)
	}
}

// Frames arrive from several goroutines; the redaction hook and the log's
// bookkeeping hold up under the race detector.
func TestAuditLogRedactsConcurrently(t *testing.T) {
	var buf bytes.Buffer
	log := NewAuditLog(&syncWriter{w: &buf}, AuditOptions{
		RedactArgs: func(string, json.RawMessage) json.RawMessage { return json.RawMessage(`"x"`) },
	})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				id := string(rune('a'+g)) + "-" + string(rune('0'+i%10)) + string(rune('0'+i/10))
				log.Frame(FromWorker, &wire.ApprovalRequest{ID: id, Tool: "t", Args: json.RawMessage(`{"k":"SECRET-ARG"}`)})
				log.Frame(ToWorker, &wire.ApprovalDecision{ID: id, Decision: wire.DecisionAllowOnce, Args: json.RawMessage(`{"k":"SECRET-ARG"}`)})
			}
		})
	}
	wg.Wait()
	must(t, log.Err())
	if strings.Contains(buf.String(), "SECRET-ARG") {
		t.Error("a redacted argument was recorded")
	}
	if n, _, err := VerifyAuditLog(bytes.NewReader(buf.Bytes())); err != nil || n != 800 {
		t.Errorf("VerifyAuditLog = %d, %v", n, err)
	}
	if len(log.asked) != 0 {
		t.Errorf("%d approval requests still remembered", len(log.asked))
	}
}

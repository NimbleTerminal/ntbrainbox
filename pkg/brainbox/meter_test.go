// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

// costlyDriver reports a fixed cost and usage for every turn.
func costlyDriver(cost float64) *fakeDriver {
	return &fakeDriver{prompt: func(context.Context, *wire.Prompt, worker.Host) *wire.TurnComplete {
		return &wire.TurnComplete{Text: "ok", CostUSD: cost,
			Usage: &wire.Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 3, CacheWriteTokens: 2}}
	}}
}

func TestStatsAddUp(t *testing.T) {
	var zoomed []string
	script := []string{"tools", "deny", "cancel"}
	d := &fakeDriver{}
	d.prompt = func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		switch p.Text {
		case "tools":
			host.Emit(&wire.Tool{Turn: p.Turn, ID: "c1", Name: "chart.visible_range", Host: true, Phase: wire.ToolStarted})
			_, _ = host.CallTool(ctx, p.Turn, "chart.visible_range", nil)
			host.Emit(&wire.Tool{Turn: p.Turn, ID: "c1", Name: "chart.visible_range", Host: true, Phase: wire.ToolCompleted})
			for i, id := range []string{"c2", "c3"} {
				host.Emit(&wire.Tool{Turn: p.Turn, ID: id, Name: "chart.zoom", Host: true, Phase: wire.ToolStarted})
				args := json.RawMessage(fmt.Sprintf(`{"from":"a%d","to":"b"}`, i))
				_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.zoom", Host: true, Args: args})
				_, _ = host.CallTool(ctx, p.Turn, "chart.zoom", args)
				host.Emit(&wire.Tool{Turn: p.Turn, ID: id, Name: "chart.zoom", Host: true, Phase: wire.ToolCompleted})
			}
			return &wire.TurnComplete{CostUSD: 0.25, Usage: &wire.Usage{InputTokens: 100, OutputTokens: 20}}
		case "deny":
			host.Emit(&wire.Tool{Turn: p.Turn, ID: "c4", Name: "bash", Phase: wire.ToolStarted})
			_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "bash"})
			host.Emit(&wire.Tool{Turn: p.Turn, ID: "c4", Name: "bash", Phase: wire.ToolCompleted, IsError: true})
			return &wire.TurnComplete{Status: wire.StatusError, Error: "refused", CostUSD: 0.5,
				Usage: &wire.Usage{InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3, CacheWriteTokens: 4}}
		default:
			_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "deploy"})
			return &wire.TurnComplete{}
		}
	}
	s := start(t, d, Config{Tools: chartTools(t, &zoomed)})
	if st := s.Stats(); st.Turns != 0 || st.CostReported || st.Started.IsZero() {
		t.Errorf("fresh session stats = %+v", st)
	}

	for _, text := range script {
		turn := prompt(t, s, text)
		for done := false; !done; {
			switch f := next(t, s).(type) {
			case *wire.ApprovalRequest:
				switch f.Tool {
				case "chart.zoom":
					must(t, s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowSession}))
				case "bash":
					must(t, s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionDeny}))
				case "deploy":
					must(t, s.Cancel(turn))
				}
			case *wire.TurnComplete:
				done = true
			}
		}
	}

	got := s.Stats()
	got.Started, got.TurnTime = time.Time{}, 0
	want := Stats{
		Turns: 3, TurnsSucceeded: 1, TurnsFailed: 1, TurnsCancelled: 1,
		Usage:        wire.Usage{InputTokens: 101, OutputTokens: 22, CacheReadTokens: 3, CacheWriteTokens: 4},
		CostUSD:      0.75,
		CostReported: true,
		ToolCalls:    4, ToolErrors: 1,
		ToolCallsByName: map[string]int{"chart.visible_range": 1, "chart.zoom": 2, "bash": 1},
		HostToolCalls:   3,
		// chart.zoom asked once, then was allowed for the session; bash was
		// denied; deploy was withdrawn when its turn was cancelled.
		ApprovalsRequested: 4, ApprovalsAllowed: 2, ApprovalsAuto: 1, ApprovalsDenied: 1, ApprovalsWithdrawn: 1,
	}
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("stats:\n got %+v\nwant %+v", got, want)
	}
	if s.Stats().TurnTime <= 0 {
		t.Error("turn time was not measured")
	}
	// The snapshot is a copy.
	snap := s.Stats()
	snap.ToolCallsByName["bash"] = 99
	if s.Stats().ToolCallsByName["bash"] != 1 {
		t.Error("Stats returned the session's own map")
	}
	_ = s.Close()
	if s.Stats().Turns != 3 {
		t.Error("Stats is not readable after Close")
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCostAndTurnCaps(t *testing.T) {
	t.Run("cost", func(t *testing.T) {
		d := costlyDriver(0.40)
		s := start(t, d, Config{Budget: Budget{MaxCostUSD: 1.00}})
		if d.init.MaxCostUSD != 1.00 {
			t.Errorf("the worker was told a cap of %v, want 1.00", d.init.MaxCostUSD)
		}
		for i := range 3 {
			prompt(t, s, "go")
			tc := nextOf[*wire.TurnComplete](t, s)
			if tc.Status != wire.StatusSuccess {
				t.Fatalf("turn %d = %+v", i, tc)
			}
		}
		// 1.20 spent against a cap of 1.00: the third turn overshot, as
		// documented, and the session says so and takes no more.
		ev := nextOf[*BudgetExceeded](t, s)
		if ev.Limit != LimitCost || ev.Cancelled {
			t.Errorf("event = %+v", ev)
		}
		_, err := s.Prompt(context.Background(), Prompt{Text: "one more"})
		if !errors.Is(err, ErrBudgetExceeded) || !strings.Contains(err.Error(), LimitCost) {
			t.Errorf("Prompt over the cost cap: %v", err)
		}
		if st := s.Stats(); st.Turns != 3 || st.CostUSD < 1.19 || st.CostUSD > 1.21 {
			t.Errorf("stats = %+v; the refused prompt must not count as a turn", st)
		}
	})
	t.Run("turns", func(t *testing.T) {
		s := start(t, costlyDriver(0), Config{Budget: Budget{MaxTurns: 2}})
		for range 2 {
			prompt(t, s, "go")
			nextOf[*wire.TurnComplete](t, s)
		}
		_, err := s.Prompt(context.Background(), Prompt{Text: "third"})
		if !errors.Is(err, ErrBudgetExceeded) || !strings.Contains(err.Error(), LimitTurns) {
			t.Errorf("Prompt over the turn cap: %v", err)
		}
	})
	t.Run("no budget, no limits", func(t *testing.T) {
		d := costlyDriver(1000)
		s := start(t, d, Config{})
		for range 3 {
			prompt(t, s, "go")
			if f := next(t, s); f.FrameType() != wire.TypeTurnComplete {
				t.Fatalf("got %s with no budget set", f.FrameType())
			}
		}
		if d.init.MaxCostUSD != 0 {
			t.Errorf("worker was told a cap of %v with no budget set", d.init.MaxCostUSD)
		}
	})
}

func TestToolCallCapCancelsTheTurn(t *testing.T) {
	var mu sync.Mutex
	started := 0
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		for i := 0; ctx.Err() == nil && i < 1000; i++ {
			mu.Lock()
			started++
			mu.Unlock()
			host.Emit(&wire.Tool{Turn: p.Turn, ID: fmt.Sprint("c", i), Name: "bash", Phase: wire.ToolStarted})
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Millisecond):
			}
		}
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Budget: Budget{MaxToolCallsPerTurn: 3}})
	turn := prompt(t, s, "loop forever")

	var order []string
	for {
		f := next(t, s)
		order = append(order, f.FrameType())
		if ev, ok := f.(*BudgetExceeded); ok {
			if ev.Turn != turn || ev.Limit != LimitToolCalls || !ev.Cancelled {
				t.Errorf("event = %+v", ev)
			}
		}
		if tc, ok := f.(*wire.TurnComplete); ok {
			if tc.Status != wire.StatusCancelled {
				t.Errorf("turn = %+v, want cancelled", tc)
			}
			break
		}
	}
	// The explanation arrives before the completion it explains.
	if n := len(order); n < 2 || order[n-2] != "budget_exceeded" {
		t.Errorf("event order = %v; budget_exceeded must come just before turn_complete", order)
	}
	mu.Lock()
	n := started
	mu.Unlock()
	if n < 4 || n > 20 {
		t.Errorf("the agent started %d tool calls against a cap of 3; it should be stopped soon after the 4th", n)
	}
	// The cap is per turn: the next turn starts from zero.
	d.prompt = nil
	prompt(t, s, "again")
	if tc := nextOf[*wire.TurnComplete](t, s); tc.Status != wire.StatusSuccess {
		t.Errorf("turn after a capped one = %+v", tc)
	}
}

func TestTurnTimeCapCancelsTheTurn(t *testing.T) {
	d := &fakeDriver{prompt: func(ctx context.Context, _ *wire.Prompt, _ worker.Host) *wire.TurnComplete {
		<-ctx.Done()
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Budget: Budget{MaxTurnTime: 80 * time.Millisecond}})
	began := time.Now()
	turn := prompt(t, s, "hang")
	ev := nextOf[*BudgetExceeded](t, s)
	tc := nextOf[*wire.TurnComplete](t, s)
	if ev.Turn != turn || ev.Limit != LimitTurnTime || !ev.Cancelled || tc.Status != wire.StatusCancelled {
		t.Errorf("event %+v, turn %+v", ev, tc)
	}
	if took := time.Since(began); took < 80*time.Millisecond || took > 3*time.Second {
		t.Errorf("turn was cancelled after %v, want about 80ms", took)
	}
	// A turn that finishes in time is left alone, and its timer does not
	// fire into a later turn.
	d.prompt = nil
	prompt(t, s, "quick")
	if tc := nextOf[*wire.TurnComplete](t, s); tc.Status != wire.StatusSuccess {
		t.Errorf("quick turn = %+v", tc)
	}
	time.Sleep(150 * time.Millisecond)
	select {
	case f := <-s.Events():
		t.Errorf("stray event after the quick turn: %#v", f)
	default:
	}
}

func auditedSession(t *testing.T, content bool) (*Session, *bytes.Buffer, *AuditLog) {
	t.Helper()
	var zoomed []string
	var buf bytes.Buffer
	clock := time.Date(2026, 11, 15, 14, 0, 0, 0, time.UTC)
	log := NewAuditLog(&syncWriter{w: &buf}, AuditOptions{Content: content,
		Now: func() time.Time { clock = clock.Add(time.Second); return clock }})
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		host.Emit(&wire.Status{Turn: p.Turn, Phase: wire.PhaseThinking})
		host.Emit(&wire.TextDelta{Turn: p.Turn, Text: "SECRET-REPLY"})
		args := json.RawMessage(`{"from":"14:30","to":"14:35"}`)
		host.Emit(&wire.Tool{Turn: p.Turn, ID: "c1", Name: "chart.zoom", Host: true, Phase: wire.ToolStarted, Args: args})
		dec, _ := host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.zoom", Host: true, ToolCall: "c1", Args: args, Reason: "changes the view"})
		res, _ := host.CallTool(ctx, p.Turn, "chart.zoom", args)
		host.Emit(&wire.Tool{Turn: p.Turn, ID: "c1", Name: "chart.zoom", Host: true, Phase: wire.ToolCompleted, Result: "SECRET-RESULT"})
		_, _ = dec, res
		return &wire.TurnComplete{Text: "SECRET-REPLY", CostUSD: 0.02, Usage: &wire.Usage{InputTokens: 7, OutputTokens: 3}}
	}}
	s := start(t, d, Config{Tools: chartTools(t, &zoomed), Observer: log, Model: "m1", SystemPrompt: "SECRET-SYSTEM",
		Budget: Budget{MaxCostUSD: 0.01}})
	_, err := s.Prompt(context.Background(), Prompt{Text: "SECRET-PROMPT"})
	must(t, err)
	req := nextOf[*wire.ApprovalRequest](t, s)
	must(t, s.Decide(req.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}))
	nextOf[*BudgetExceeded](t, s)
	_ = s.Close()
	must(t, log.Err())
	return s, &buf, log
}

type syncWriter struct {
	mu sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func auditTypes(t *testing.T, log []byte) (types []string, byType map[string]map[string]any) {
	t.Helper()
	byType = map[string]map[string]any{}
	for i, line := range bytes.Split(bytes.TrimSpace(log), []byte("\n")) {
		var rec struct {
			Seq  int
			Time string
			Dir  string
			Type string
			Data map[string]any
		}
		must(t, json.Unmarshal(line, &rec))
		if rec.Seq != i+1 || rec.Time == "" {
			t.Errorf("record %d has seq %d, time %q", i+1, rec.Seq, rec.Time)
		}
		tag := rec.Type
		if rec.Type == "tool" {
			tag += ":" + rec.Data["phase"].(string)
		}
		types = append(types, rec.Dir+" "+tag)
		byType[tag] = rec.Data
	}
	return types, byType
}

func TestAuditLogRecordsWhatTheAgentDid(t *testing.T) {
	_, buf, log := auditedSession(t, false)
	types, rec := auditTypes(t, buf.Bytes())

	want := []string{
		"to_worker init", "from_worker ready", "to_worker prompt",
		"from_worker tool:started", "from_worker approval_request", "to_worker approval_decision",
		"from_worker host_tool_request", "to_worker host_tool_response", "from_worker tool:completed",
		"from_worker turn_complete", "local budget_exceeded", "to_worker close", "local exit",
	}
	if strings.Join(types, " | ") != strings.Join(want, " | ") {
		t.Errorf("audit records:\n got %v\nwant %v", types, want)
	}

	// What the agent was given, did, was allowed, and cost is all there.
	if tools := fmt.Sprint(rec["init"]["tools"]); !strings.Contains(tools, "chart.zoom") || !strings.Contains(tools, "read_only:false") {
		t.Errorf("init tools = %s", tools)
	}
	if rec["init"]["model"] != "m1" || rec["init"]["max_cost_usd"] != 0.01 || rec["init"]["topology"] != "direct" {
		t.Errorf("init = %v", rec["init"])
	}
	if args := fmt.Sprint(rec["tool:started"]["args"]); !strings.Contains(args, "14:30") || rec["tool:started"]["name"] != "chart.zoom" {
		t.Errorf("tool started = %v", rec["tool:started"])
	}
	if rec["approval_request"]["tool"] != "chart.zoom" || rec["approval_request"]["reason"] != "changes the view" ||
		rec["approval_decision"]["decision"] != "allow_once" || rec["approval_decision"]["id"] != rec["approval_request"]["id"] {
		t.Errorf("approval = %v -> %v", rec["approval_request"], rec["approval_decision"])
	}
	if tc := rec["turn_complete"]; tc["status"] != "success" || tc["cost_usd"] != 0.02 || fmt.Sprint(tc["usage"]) != "map[input_tokens:7 output_tokens:3]" {
		t.Errorf("turn_complete = %v", tc)
	}
	if rec["budget_exceeded"]["limit"] != "cost" || rec["exit"]["expected"] != true {
		t.Errorf("local records = %v, %v", rec["budget_exceeded"], rec["exit"])
	}

	// What was said is not, by default: only its size.
	if strings.Contains(buf.String(), "SECRET") {
		t.Errorf("the default audit log contains conversation content:\n%s", buf.String())
	}
	if rec["prompt"]["text_bytes"] != float64(len("SECRET-PROMPT")) || rec["turn_complete"]["text_bytes"] != float64(len("SECRET-REPLY")) ||
		rec["tool:completed"]["result_bytes"] != float64(len("SECRET-RESULT")) || rec["init"]["system_prompt_bytes"] != float64(len("SECRET-SYSTEM")) {
		t.Errorf("sizes: prompt %v, reply %v, result %v, system %v", rec["prompt"], rec["turn_complete"], rec["tool:completed"], rec["init"])
	}

	n, head, err := VerifyAuditLog(bytes.NewReader(buf.Bytes()))
	wantN, wantHead := log.Head()
	if err != nil || n != len(want) || n != wantN || head != wantHead || len(head) != 64 {
		t.Errorf("VerifyAuditLog = %d, %q, %v; Head = %d, %q", n, head, err, wantN, wantHead)
	}
}

func TestAuditLogWithContent(t *testing.T) {
	_, buf, _ := auditedSession(t, true)
	_, rec := auditTypes(t, buf.Bytes())
	if rec["prompt"]["text"] != "SECRET-PROMPT" || rec["turn_complete"]["text"] != "SECRET-REPLY" || rec["tool:completed"]["result"] != "SECRET-RESULT" {
		t.Errorf("content records: %v, %v, %v", rec["prompt"], rec["turn_complete"], rec["tool:completed"])
	}
	// The system prompt and streaming deltas are still left out.
	if strings.Contains(buf.String(), "SECRET-SYSTEM") || strings.Contains(buf.String(), "text_delta") || strings.Contains(buf.String(), `"status"`+`,`) {
		t.Errorf("content log holds more than documented:\n%s", buf.String())
	}
}

func TestAuditLogDetectsTampering(t *testing.T) {
	_, buf, log := auditedSession(t, false)
	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	join := func(ls [][]byte) *bytes.Reader { return bytes.NewReader(append(bytes.Join(ls, []byte("\n")), '\n')) }
	clone := func() [][]byte {
		out := make([][]byte, len(lines))
		for i, l := range lines {
			out[i] = bytes.Clone(l)
		}
		return out
	}

	edited := clone()
	edited[4] = bytes.Replace(edited[4], []byte("chart.zoom"), []byte("chart.read"), 1)
	removed := append(clone()[:5], clone()[6:]...)
	swapped := clone()
	swapped[3], swapped[4] = swapped[4], swapped[3]
	garbage := clone()
	garbage[2] = []byte("not json")

	for name, ls := range map[string][][]byte{"edited": edited, "removed": removed, "reordered": swapped, "corrupted": garbage} {
		if _, _, err := VerifyAuditLog(join(ls)); !errors.Is(err, ErrAuditTampered) {
			t.Errorf("%s log: err = %v, want ErrAuditTampered", name, err)
		}
	}

	// The chain alone cannot see a cut-off tail or an altered last record.
	// The stored head can.
	wantN, wantHead := log.Head()
	truncated := clone()[:len(lines)-3]
	n, head, err := VerifyAuditLog(join(truncated))
	if err != nil {
		t.Errorf("a truncated log should pass the chain check: %v", err)
	}
	if n == wantN || head == wantHead {
		t.Error("a truncated log matches the stored head")
	}
	lastEdited := clone()
	lastEdited[len(lines)-1] = bytes.Replace(lastEdited[len(lines)-1], []byte("true"), []byte("false"), 1)
	if _, head, err := VerifyAuditLog(join(lastEdited)); err != nil || head == wantHead {
		t.Errorf("altered last record: err %v, head matches stored = %v; the stored head must expose it", err, head == wantHead)
	}
	if n, head, err := VerifyAuditLog(strings.NewReader("")); n != 0 || head != "" || err != nil {
		t.Errorf("empty log = %d, %q, %v", n, head, err)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestAuditLogWriteFailureDoesNotStopTheSession(t *testing.T) {
	log := NewAuditLog(failWriter{}, AuditOptions{})
	s := start(t, &fakeDriver{}, Config{Observer: log})
	prompt(t, s, "hi")
	if tc := nextOf[*wire.TurnComplete](t, s); tc.Status != wire.StatusSuccess {
		t.Errorf("turn = %+v", tc)
	}
	if err := log.Err(); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("Err = %v", err)
	}
}

func TestObserversFanOut(t *testing.T) {
	var a, b []string
	var mu sync.Mutex
	rec := func(dst *[]string) Observer {
		return ObserverFunc(func(_ Direction, f wire.Frame) {
			mu.Lock()
			*dst = append(*dst, f.FrameType())
			mu.Unlock()
		})
	}
	s := start(t, &fakeDriver{}, Config{Observer: Observers(rec(&a), nil, rec(&b))})
	_ = s.Close()
	mu.Lock()
	defer mu.Unlock()
	if len(a) == 0 || strings.Join(a, ",") != strings.Join(b, ",") {
		t.Errorf("observers saw %v and %v", a, b)
	}
}

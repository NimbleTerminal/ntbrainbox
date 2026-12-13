// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

// callResult runs a host tool the way a worker that skips the gate would,
// and says what came back.
func callResult(ctx context.Context, host worker.Host, turn, name, args string) string {
	res, err := host.CallTool(ctx, turn, name, json.RawMessage(args))
	var te *worker.ToolError
	switch {
	case errors.As(err, &te):
		return "ERR " + te.Message
	case err != nil:
		return "FAIL " + err.Error()
	}
	return string(res)
}

func allowAll(basis wire.DecisionBasis) ApprovalHandler {
	return func(context.Context, *wire.ApprovalRequest) wire.ApprovalDecision {
		return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce, Basis: basis}
	}
}

// A worker that asks for a host tool without having been given approval is
// refused by the session, whatever the worker itself would have done.
func TestSessionRefusesAnUnapprovedHostTool(t *testing.T) {
	var zoomed []string
	var got [2]string
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		got[0] = callResult(ctx, host, p.Turn, "chart.zoom", `{"from":"14:30","to":"14:35"}`)
		got[1] = callResult(ctx, host, p.Turn, "chart.visible_range", ``)
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Tools: chartTools(t, &zoomed), Approve: allowAll(wire.BasisHuman)})
	prompt(t, s, "go")
	nextOf[*wire.TurnComplete](t, s)

	if !strings.HasPrefix(got[0], "ERR ") || !strings.Contains(got[0], "not approved") {
		t.Errorf("unapproved call = %q, want a refusal", got[0])
	}
	if len(zoomed) != 0 {
		t.Errorf("the handler ran without approval: %v", zoomed)
	}
	if got[1] != `{"from":"14:00","to":"15:00"}` {
		t.Errorf("read-only call = %q; it needs no approval", got[1])
	}
	st := s.Stats()
	if st.HostToolCalls != 1 || st.HostToolsRefused != 1 {
		t.Errorf("stats = %+v, want one call run and one refused", st)
	}
}

// An approval covers one call, of the tool and with the arguments that were
// approved.
func TestAnApprovalCoversOneCallWithItsArguments(t *testing.T) {
	var zoomed []string
	approved := `{"from":"14:30","to":"14:35"}`
	steps := map[string]string{}
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		ask := func(args string) {
			_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.zoom", Host: true, Args: json.RawMessage(args)})
		}
		ask(approved)
		steps["other args"] = callResult(ctx, host, p.Turn, "chart.zoom", `{"from":"09:00","to":"16:00"}`)
		// The same object, written differently, is the same arguments.
		steps["approved"] = callResult(ctx, host, p.Turn, "chart.zoom", `{ "to": "14:35", "from": "14:30" }`)
		steps["again"] = callResult(ctx, host, p.Turn, "chart.zoom", approved)
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Tools: chartTools(t, &zoomed), Approve: allowAll(wire.BasisHuman)})
	prompt(t, s, "go")
	nextOf[*wire.TurnComplete](t, s)

	if !strings.Contains(steps["other args"], "not approved") {
		t.Errorf("call with other arguments = %q, want a refusal", steps["other args"])
	}
	if steps["approved"] != `"zoomed"` {
		t.Errorf("approved call = %q", steps["approved"])
	}
	if !strings.Contains(steps["again"], "not approved") {
		t.Errorf("second use of one approval = %q, want a refusal", steps["again"])
	}
	if len(zoomed) != 1 || zoomed[0] != "14:30-14:35" {
		t.Errorf("handler ran for %v", zoomed)
	}
}

// When the decision replaces the arguments, those are what may run.
func TestAnApprovalWithChangedArgumentsCoversThose(t *testing.T) {
	var zoomed []string
	var asked, changed string
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.zoom", Host: true,
			Args: json.RawMessage(`{"from":"09:00","to":"16:00"}`)})
		asked = callResult(ctx, host, p.Turn, "chart.zoom", `{"from":"09:00","to":"16:00"}`)
		changed = callResult(ctx, host, p.Turn, "chart.zoom", `{"from":"10:00","to":"11:00"}`)
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Tools: chartTools(t, &zoomed),
		Approve: func(context.Context, *wire.ApprovalRequest) wire.ApprovalDecision {
			return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce, Args: json.RawMessage(`{"from":"10:00","to":"11:00"}`)}
		}})
	prompt(t, s, "go")
	nextOf[*wire.TurnComplete](t, s)
	if !strings.Contains(asked, "not approved") || changed != `"zoomed"` {
		t.Errorf("asked-for arguments = %q, changed arguments = %q", asked, changed)
	}
}

// A denial, an approval for another tool, and an approval from a turn that
// has ended all leave the call refused.
func TestWhatDoesNotApproveAHostTool(t *testing.T) {
	var zoomed []string
	args := `{"from":"14:30","to":"14:35"}`
	tools := chartTools(t, &zoomed)
	must(t, tools.Register(wire.ToolSpec{Name: "chart.reset", Description: "Reset the chart."},
		func(context.Context, json.RawMessage) (any, error) { return "reset", nil }))
	var mu sync.Mutex
	got := map[string]string{}
	turns := 0
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		mu.Lock()
		defer mu.Unlock()
		turns++
		if turns == 2 {
			got["earlier turn"] = callResult(ctx, host, p.Turn, "chart.zoom", args)
			return &wire.TurnComplete{}
		}
		_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.reset", Host: true, Args: json.RawMessage(args)})
		got["other tool"] = callResult(ctx, host, p.Turn, "chart.zoom", args)
		_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.zoom", Host: true, Args: json.RawMessage(`{"deny":true}`)})
		got["denied"] = callResult(ctx, host, p.Turn, "chart.zoom", `{"deny":true}`)
		// Approved, and left unused when the turn ends.
		_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.zoom", Host: true, Args: json.RawMessage(args)})
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Tools: tools,
		Approve: func(_ context.Context, req *wire.ApprovalRequest) wire.ApprovalDecision {
			if strings.Contains(string(req.Args), "deny") {
				return wire.ApprovalDecision{Decision: wire.DecisionDeny}
			}
			return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
		}})
	prompt(t, s, "one")
	nextOf[*wire.TurnComplete](t, s)
	prompt(t, s, "two")
	nextOf[*wire.TurnComplete](t, s)
	mu.Lock()
	defer mu.Unlock()
	for _, k := range []string{"other tool", "denied", "earlier turn"} {
		if !strings.Contains(got[k], "not approved") {
			t.Errorf("%s: call = %q, want a refusal", k, got[k])
		}
	}
	if len(zoomed) != 0 {
		t.Errorf("handler ran for %v", zoomed)
	}
}

// Allowing a tool for the session approves its later calls without asking
// anyone, and each still needs the worker to have asked.
func TestAllowForSessionStillNeedsTheWorkerToAsk(t *testing.T) {
	var zoomed []string
	args := `{"from":"14:30","to":"14:35"}`
	var got []string
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		for range 2 {
			_, _ = host.Approve(ctx, &wire.ApprovalRequest{Turn: p.Turn, Tool: "chart.zoom", Host: true, Args: json.RawMessage(args)})
			got = append(got, callResult(ctx, host, p.Turn, "chart.zoom", args))
		}
		got = append(got, callResult(ctx, host, p.Turn, "chart.zoom", args))
		return &wire.TurnComplete{}
	}}
	asked := 0
	s := start(t, d, Config{Tools: chartTools(t, &zoomed),
		Approve: func(context.Context, *wire.ApprovalRequest) wire.ApprovalDecision {
			asked++
			return wire.ApprovalDecision{Decision: wire.DecisionAllowSession}
		}})
	prompt(t, s, "go")
	nextOf[*wire.TurnComplete](t, s)
	if asked != 1 {
		t.Errorf("the handler was asked %d times, want once", asked)
	}
	if len(got) != 3 || got[0] != `"zoomed"` || got[1] != `"zoomed"` || !strings.Contains(got[2], "not approved") {
		t.Errorf("calls = %q", got)
	}
}

// The gate a driver uses still works end to end, concurrently.
func TestToolGateCallsPassTheSessionCheck(t *testing.T) {
	var zoomed []string
	tools := chartTools(t, &zoomed)
	spec, _ := tools.Lookup("chart.zoom")
	const n = 16
	errs := make([]string, n)
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		gate := &worker.ToolGate{Host: host, Turn: p.Turn}
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// Every call has the same arguments and a call id of its own.
				out, err := gate.Call(ctx, spec, "", json.RawMessage(`{"from":"14:30","to":"14:35"}`))
				if err != nil || out.IsError {
					errs[i] = out.Text
					if err != nil {
						errs[i] = err.Error()
					}
				}
			}()
		}
		wg.Wait()
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{Tools: tools, Approve: allowAll(wire.BasisPolicy)})
	prompt(t, s, "go")
	nextOf[*wire.TurnComplete](t, s)
	for i, e := range errs {
		if e != "" {
			t.Errorf("call %d: %s", i, e)
		}
	}
	if len(zoomed) != n {
		t.Errorf("handler ran %d times, want %d", len(zoomed), n)
	}
	if st := s.Stats(); st.HostToolCalls != n || st.HostToolsRefused != 0 {
		t.Errorf("stats = %+v", st)
	}
}

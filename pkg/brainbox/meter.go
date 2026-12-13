// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"errors"
	"maps"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// Stats is a session's running totals. The session counts them itself from
// the frames it sends and receives.
//
// Who to believe: tool calls, host tool calls, approvals and turn times are
// observed by the host. Usage and CostUSD are what the worker reported about
// itself. For a worker the host does not trust, they are a claim, not a
// measurement; a trustworthy figure needs the host to see the model traffic.
type Stats struct {
	Started time.Time

	// Turns counts prompts sent. The three below count how they ended;
	// a turn still running is in none of them.
	Turns          int
	TurnsSucceeded int
	TurnsCancelled int
	TurnsFailed    int
	// TurnTime is the total wall-clock time of finished turns.
	TurnTime time.Duration

	// Usage and CostUSD are totals over finished turns. CostReported is
	// false if no turn has reported any, in which case zero means unknown.
	Usage        wire.Usage
	CostUSD      float64
	CostReported bool

	// ToolCalls counts tool calls the worker reported starting, of any
	// kind, and ToolErrors those that ended in an error or a denial.
	ToolCalls       int
	ToolErrors      int
	ToolCallsByName map[string]int
	// HostToolCalls counts host-bridged tools the host actually ran.
	HostToolCalls int
	// HostToolsRefused counts requests for a host tool that the session
	// turned away because no approval covered them. A worker that behaves
	// never causes one, so anything above zero deserves a look.
	HostToolsRefused int

	ApprovalsRequested int
	// ApprovalsAuto counts requests answered from an earlier allow for the
	// session, without asking anyone. They are included in ApprovalsAllowed.
	ApprovalsAuto      int
	ApprovalsAllowed   int
	ApprovalsDenied    int
	ApprovalsWithdrawn int
}

// Budget limits a session. The zero value sets no limits. Limits are
// enforced by the host, so they hold whatever the worker does.
type Budget struct {
	// MaxCostUSD caps the session's total reported cost. It is checked
	// before each prompt: a session at or over the cap accepts no more
	// prompts. The remaining amount is also passed to the worker, and a
	// driver whose harness can stop mid-turn on cost does so. Because cost
	// is known only as turns finish, the last turn can overshoot.
	MaxCostUSD float64
	// MaxTurns caps the number of prompts.
	MaxTurns int
	// MaxToolCallsPerTurn cancels a turn that starts more tool calls.
	MaxToolCallsPerTurn int
	// MaxTurnTime cancels a turn that runs longer.
	MaxTurnTime time.Duration
}

// ErrBudgetExceeded is returned by Prompt when the session's budget allows
// no further turn.
var ErrBudgetExceeded = errors.New("brainbox: session budget exceeded")

// Limits named by [BudgetExceeded].
const (
	LimitCost      = "cost"
	LimitTurns     = "turns"
	LimitToolCalls = "tool_calls_per_turn"
	LimitTurnTime  = "turn_time"
)

// BudgetExceeded is delivered on [Session.Events] when a limit is hit. When
// the limit cancelled a turn, it arrives just before that turn's
// TurnComplete. It is never sent on the wire.
type BudgetExceeded struct {
	// Turn is the turn that hit the limit.
	Turn string
	// Limit is one of the Limit constants.
	Limit string
	// Cancelled reports that the session cancelled the turn because of it.
	Cancelled bool
}

// FrameType returns "budget_exceeded".
func (*BudgetExceeded) FrameType() string { return "budget_exceeded" }

// meter is the session's bookkeeping. Its methods are called with the
// session's mutex held.
type meter struct {
	stats  Stats
	budget Budget

	turnStart map[string]time.Time
	turnTools map[string]int
	turnTimer map[string]*time.Timer
	// tripped holds, per running turn, the limit that made the session
	// cancel it.
	tripped map[string]string
}

func newMeter(b Budget, now time.Time) *meter {
	return &meter{
		budget:    b,
		stats:     Stats{Started: now, ToolCallsByName: map[string]int{}},
		turnStart: map[string]time.Time{},
		turnTools: map[string]int{},
		turnTimer: map[string]*time.Timer{},
		tripped:   map[string]string{},
	}
}

func (m *meter) snapshot() Stats {
	s := m.stats
	s.ToolCallsByName = maps.Clone(m.stats.ToolCallsByName)
	return s
}

// admit says whether the budget allows another prompt, and if not, which
// limit forbids it.
func (m *meter) admit() (limit string, ok bool) {
	if m.budget.MaxTurns > 0 && m.stats.Turns >= m.budget.MaxTurns {
		return LimitTurns, false
	}
	if m.budget.MaxCostUSD > 0 && m.stats.CostUSD >= m.budget.MaxCostUSD {
		return LimitCost, false
	}
	return "", true
}

// trip records that a turn hit a limit. It reports whether this is the
// first limit the turn has hit, in which case the caller cancels the turn.
func (m *meter) trip(turn, limit string) bool {
	if _, running := m.turnStart[turn]; !running {
		return false
	}
	if _, already := m.tripped[turn]; already {
		return false
	}
	m.tripped[turn] = limit
	return true
}

// toolStarted counts a tool call and reports whether it put the turn over
// its tool-call limit.
func (m *meter) toolStarted(f *wire.Tool) (over bool) {
	m.stats.ToolCalls++
	m.stats.ToolCallsByName[f.Name]++
	m.turnTools[f.Turn]++
	return m.budget.MaxToolCallsPerTurn > 0 && m.turnTools[f.Turn] > m.budget.MaxToolCallsPerTurn
}

// turnDone folds a finished turn into the totals. It returns the limit that
// cancelled the turn, if one did, and whether the cost cap is now reached.
func (m *meter) turnDone(tc *wire.TurnComplete, now time.Time) (tripped string, costReached bool) {
	if start, ok := m.turnStart[tc.Turn]; ok {
		m.stats.TurnTime += now.Sub(start)
	}
	if t := m.turnTimer[tc.Turn]; t != nil {
		t.Stop()
	}
	tripped = m.tripped[tc.Turn]
	delete(m.turnStart, tc.Turn)
	delete(m.turnTools, tc.Turn)
	delete(m.turnTimer, tc.Turn)
	delete(m.tripped, tc.Turn)

	switch tc.Status {
	case wire.StatusSuccess:
		m.stats.TurnsSucceeded++
	case wire.StatusCancelled:
		m.stats.TurnsCancelled++
	default:
		m.stats.TurnsFailed++
	}
	if tc.Usage != nil {
		m.stats.CostReported = true
		m.stats.Usage.InputTokens += tc.Usage.InputTokens
		m.stats.Usage.OutputTokens += tc.Usage.OutputTokens
		m.stats.Usage.CacheReadTokens += tc.Usage.CacheReadTokens
		m.stats.Usage.CacheWriteTokens += tc.Usage.CacheWriteTokens
	}
	if tc.CostUSD > 0 {
		m.stats.CostReported = true
		m.stats.CostUSD += tc.CostUSD
	}
	costReached = m.budget.MaxCostUSD > 0 && m.stats.CostUSD >= m.budget.MaxCostUSD
	return tripped, costReached
}

func (m *meter) stopTimers() {
	for _, t := range m.turnTimer {
		t.Stop()
	}
}

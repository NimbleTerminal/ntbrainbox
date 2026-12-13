// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

const wait = 10 * time.Second

type fakeRun struct {
	t        *testing.T
	s        *brainbox.Session
	argvPath string
	pidPath  string
}

type runOpts struct {
	tools   *brainbox.HostTools
	env     []string
	cfg     brainbox.Config
	stop    time.Duration
	approve brainbox.ApprovalHandler
	// skipAuth sets Options.SkipAuthCheck.
	skipAuth bool
}

func fakeDriver(t *testing.T, recording string, o runOpts) (*Driver, *fakeRun) {
	t.Helper()
	dir := t.TempDir()
	r := &fakeRun{t: t, argvPath: filepath.Join(dir, "argv"), pidPath: filepath.Join(dir, "pid")}
	env := append([]string{envFake + "=" + recording, envDir + "=" + streamsDir,
		envArgvOut + "=" + r.argvPath, envPIDOut + "=" + r.pidPath}, o.env...)
	if o.stop == 0 {
		o.stop = 2 * time.Second
	}
	return New(Options{Binary: fakeBinary, Env: env, StartTimeout: wait, StopTimeout: o.stop, SkipAuthCheck: o.skipAuth}), r
}

// run starts a session whose CLI is the fake replaying a recording.
func run(t *testing.T, recording string, o runOpts) *fakeRun {
	t.Helper()
	d, r := fakeDriver(t, recording, o)
	cfg := o.cfg
	cfg.Launcher = brainbox.Direct(d)
	cfg.Tools = o.tools
	cfg.Approve = o.approve
	if cfg.Workspace == "" {
		cfg.Workspace = t.TempDir()
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	s, err := brainbox.Start(ctx, cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	r.s = s
	return r
}

func (r *fakeRun) prompt(text string) string {
	r.t.Helper()
	turn, err := r.s.Prompt(context.Background(), brainbox.Prompt{Text: text})
	if err != nil {
		r.t.Fatalf("Prompt: %v", err)
	}
	return turn
}

func (r *fakeRun) next() wire.Frame {
	r.t.Helper()
	select {
	case f, ok := <-r.s.Events():
		if !ok {
			r.t.Fatal("events channel closed")
		}
		return f
	case <-time.After(wait):
		r.t.Fatal("timed out waiting for an event")
		return nil
	}
}

// turn collects a turn's frames up to and including its TurnComplete.
func (r *fakeRun) turn() ([]wire.Frame, *wire.TurnComplete) {
	r.t.Helper()
	var frames []wire.Frame
	for {
		f := r.next()
		frames = append(frames, f)
		if tc, ok := f.(*wire.TurnComplete); ok {
			return frames, tc
		}
	}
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

func text(frames []wire.Frame) string {
	var b strings.Builder
	for _, d := range of[*wire.TextDelta](frames) {
		b.WriteString(d.Text)
	}
	return b.String()
}

func (r *fakeRun) argv() []string {
	r.t.Helper()
	b, err := os.ReadFile(r.argvPath)
	if err != nil {
		r.t.Fatal(err)
	}
	var a []string
	if err := json.Unmarshal(b, &a); err != nil {
		r.t.Fatal(err)
	}
	return a
}

func (r *fakeRun) pid() int {
	r.t.Helper()
	b, err := os.ReadFile(r.pidPath)
	if err != nil {
		r.t.Fatal(err)
	}
	pid, _ := strconv.Atoi(string(b))
	return pid
}

func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	return err == nil && p.Signal(syscall.Signal(0)) == nil
}

func TestTextTurn(t *testing.T) {
	r := run(t, "01-text-oneshot", runOpts{})
	ready := r.s.Ready()
	if ready.Harness != HarnessName || ready.HarnessVersion != "9.9.9" || len(ready.Session) != 36 || !r.s.Has(wire.CapResume) {
		t.Errorf("ready = %+v", ready)
	}
	turn := r.prompt("say hello")
	frames, tc := r.turn()
	// The CLI sends the text twice, as deltas and as a whole message. The
	// host must get it once.
	if got := text(frames); got != "hello from the companion" {
		t.Errorf("text delivered = %q, want it exactly once", got)
	}
	if tc.Turn != turn || tc.Status != wire.StatusSuccess || tc.Text != "hello from the companion" {
		t.Errorf("turn complete = %+v", tc)
	}
	if tc.Usage == nil || tc.Usage.OutputTokens != 8 || tc.Usage.CacheWriteTokens != 3131 || tc.CostUSD <= 0 || tc.DurationMS != 990 {
		t.Errorf("usage = %+v, cost %v, duration %v", tc.Usage, tc.CostUSD, tc.DurationMS)
	}
	if st := of[*wire.Status](frames); len(st) == 0 || st[0].Phase != wire.PhaseRequesting {
		t.Errorf("status frames = %+v", st)
	}
	for _, f := range frames {
		if _, bad := f.(*wire.Error); bad {
			t.Errorf("unexpected error frame %+v", f)
		}
	}
}

func TestTwoTurnsInOneProcess(t *testing.T) {
	r := run(t, "02-multiturn", runOpts{})
	r.prompt("remember kumquat")
	_, tc1 := r.turn()
	pid := r.pid()
	r.prompt("what was it?")
	frames, tc2 := r.turn()
	if tc1.Text != "ok" || tc2.Text != "kumquat" || text(frames) != "kumquat" {
		t.Errorf("turn results = %q then %q (streamed %q)", tc1.Text, tc2.Text, text(frames))
	}
	if r.pid() != pid {
		t.Error("the second turn ran in a different process")
	}
}

// chartTools registers the two tools the recordings call, under the names
// that map onto the recorded "mcp__nt__chart_*" tools.
func chartTools(t *testing.T) (*brainbox.HostTools, *[]string) {
	t.Helper()
	tools := brainbox.NewHostTools()
	var mu sync.Mutex
	calls := &[]string{}
	reg := func(name string, readOnly bool, result any) {
		err := tools.Register(wire.ToolSpec{Name: name, Title: "T " + name, Description: "d", ReadOnly: readOnly},
			func(_ context.Context, args json.RawMessage) (any, error) {
				mu.Lock()
				*calls = append(*calls, name+" "+string(args))
				mu.Unlock()
				return result, nil
			})
		if err != nil {
			t.Fatal(err)
		}
	}
	reg("nt.chart_visible_range", true, map[string]string{"from": "14:00"})
	reg("nt.chart_zoom", false, "zoomed")
	return tools, calls
}

func TestHostToolsAndApproval(t *testing.T) {
	tools, calls := chartTools(t)
	r := run(t, "14-sdk-mcp-over-control", runOpts{tools: tools})
	turn := r.prompt("read the range then zoom")

	var frames []wire.Frame
	var req *wire.ApprovalRequest
	for req == nil {
		f := r.next()
		frames = append(frames, f)
		req, _ = f.(*wire.ApprovalRequest)
	}
	// The request names the host's tool, not the CLI's spelling of it.
	if req.Tool != "nt.chart_zoom" || !req.Host || req.Turn != turn || req.ToolCall == "" ||
		req.Title != "T nt.chart_zoom" || !strings.Contains(string(req.Args), "14:30:00Z") {
		t.Errorf("approval request = %+v", req)
	}
	// Up to here only the read-only tool has run: it needed no approval.
	if got := *calls; len(got) != 1 || got[0] != "nt.chart_visible_range {}" {
		t.Errorf("host tool calls before approval = %v", got)
	}
	if err := r.s.Decide(req.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}); err != nil {
		t.Fatal(err)
	}
	rest, tc := r.turn()
	frames = append(frames, rest...)
	if tc.Status != wire.StatusSuccess || !strings.HasPrefix(tc.Text, "Done.") {
		t.Errorf("turn complete = %+v", tc)
	}
	if got := *calls; len(got) != 2 || !strings.HasPrefix(got[1], `nt.chart_zoom {"from":"2026-11-15T14:30:00Z"`) {
		t.Errorf("host tool calls = %v", got)
	}

	var seq []string
	for _, tf := range of[*wire.Tool](frames) {
		if !tf.Host || tf.Turn != turn || tf.ID == "" {
			t.Errorf("tool frame = %+v", tf)
		}
		seq = append(seq, tf.Phase+" "+tf.Name)
	}
	want := "started nt.chart_visible_range, completed nt.chart_visible_range, started nt.chart_zoom, completed nt.chart_zoom"
	if got := strings.Join(seq, ", "); got != want {
		t.Errorf("tool frames = %s", got)
	}
	tf := of[*wire.Tool](frames)
	if tf[0].ID != tf[1].ID || tf[2].ID != tf[3].ID || tf[2].ID != req.ToolCall {
		t.Error("started and completed frames, and the approval, do not share the call's id")
	}
	if tf[3].IsError || !strings.Contains(tf[3].Result, "zoomed") {
		t.Errorf("completed frame = %+v", tf[3])
	}
}

func TestDeniedApprovalReachesTheCLI(t *testing.T) {
	tools, calls := chartTools(t)
	denied := make(chan *wire.ApprovalRequest, 1)
	// Recording 07 has the CLI ask over the control channel. Whatever we
	// answer, the fake replays the recorded rest of the turn; what this
	// checks is that the handler is consulted and the session carries on.
	r := run(t, "07-stdio-permission-allow", runOpts{tools: tools,
		approve: func(_ context.Context, req *wire.ApprovalRequest) wire.ApprovalDecision {
			denied <- req
			return wire.ApprovalDecision{Decision: wire.DecisionDeny, Message: "not now"}
		}})
	r.prompt("zoom")
	frames, tc := r.turn()
	select {
	case req := <-denied:
		if req.Tool != "nt.chart_zoom" || !req.Host {
			t.Errorf("request = %+v", req)
		}
	default:
		t.Fatal("the approval handler was never asked")
	}
	if len(of[*wire.ApprovalRequest](frames)) != 0 {
		t.Error("an approval request was also delivered as an event despite the handler")
	}
	if tc.Status != wire.StatusSuccess {
		t.Errorf("turn complete = %+v", tc)
	}
	_ = calls
}

func TestDeniedToolIsReported(t *testing.T) {
	tools, _ := chartTools(t)
	r := run(t, "04-mcp-permission-deny", runOpts{tools: tools})
	r.prompt("zoom")
	frames, tc := r.turn()
	tf := of[*wire.Tool](frames)
	if len(tf) != 2 || tf[1].Phase != wire.ToolCompleted || !tf[1].IsError || tf[1].Result != "The user declined this action in the harness." {
		t.Fatalf("tool frames = %+v", tf)
	}
	if len(tc.Denied) != 1 || tc.Denied[0] != tf[0].ID {
		t.Errorf("denied = %v, want the call id %s", tc.Denied, tf[0].ID)
	}
	if tc.Status != wire.StatusSuccess {
		t.Errorf("a denied tool call made the whole turn %s", tc.Status)
	}
}

func TestCancelInterruptsAndTheSessionSurvives(t *testing.T) {
	r := run(t, "06-interrupt", runOpts{})
	turn := r.prompt("write an essay")
	r.next() // the turn is under way
	if err := r.s.Cancel(turn); err != nil {
		t.Fatal(err)
	}
	_, tc := r.turn()
	if tc.Turn != turn || tc.Status != wire.StatusCancelled || tc.Error != "" {
		t.Errorf("cancelled turn = %+v", tc)
	}
	pid := r.pid()
	r.prompt("still here?")
	frames, tc := r.turn()
	if tc.Status != wire.StatusSuccess || tc.Text != "still here" || text(frames) != "still here" {
		t.Errorf("turn after cancel = %+v", tc)
	}
	if r.pid() != pid || !alive(pid) {
		t.Error("cancelling a turn restarted or killed the CLI")
	}
}

// A CLI that ignores the interrupt, the closing of its input, and SIGTERM
// must still be gone when Cancel and Close have done their work.
func TestStubbornCLIIsKilled(t *testing.T) {
	r := run(t, "06-interrupt", runOpts{env: []string{envStubborn + "=1"}, stop: 300 * time.Millisecond})
	turn := r.prompt("write an essay")
	r.next()
	pid := r.pid()
	began := time.Now()
	if err := r.s.Cancel(turn); err != nil {
		t.Fatal(err)
	}
	_, tc := r.turn()
	if tc.Status != wire.StatusCancelled {
		t.Errorf("turn = %+v, want cancelled", tc)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("giving up on the CLI took %v", took)
	}
	_ = r.s.Close()
	deadline := time.Now().Add(wait)
	for alive(pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if alive(pid) {
		t.Fatalf("the CLI (pid %d) is still running after Close", pid)
	}
}

func TestCloseLeavesNoProcess(t *testing.T) {
	r := run(t, "02-multiturn", runOpts{})
	r.prompt("hi")
	r.turn()
	pid := r.pid()
	if !alive(pid) {
		t.Fatal("the CLI is not running mid-session")
	}
	_ = r.s.Close()
	if alive(pid) {
		t.Errorf("the CLI (pid %d) is still running after Close", pid)
	}
}

func TestCrashMidTurn(t *testing.T) {
	r := run(t, "08a-crash-sigkill", runOpts{})
	turn := r.prompt("essay")
	frames, tc := r.turn()
	if tc.Turn != turn || tc.Status != wire.StatusError || tc.ErrorKind != wire.ErrInternal || !strings.Contains(tc.Error, "exited") {
		t.Errorf("turn complete = %+v", tc)
	}
	if text(frames) == "" {
		t.Error("text streamed before the crash was not delivered")
	}
	errs := of[*wire.Error](frames)
	if len(errs) != 1 || !errs[0].Fatal {
		t.Errorf("error frames = %+v, want one fatal", errs)
	}
	// The session says plainly that it cannot continue.
	r.prompt("anyone there?")
	if _, tc := r.turn(); tc.Status != wire.StatusError || !strings.Contains(tc.Error, "new session") {
		t.Errorf("prompt after the crash = %+v", tc)
	}
}

func TestTurnErrorsAreClassified(t *testing.T) {
	for recording, want := range map[string]wire.ErrorKind{
		"12-not-authenticated": wire.ErrNotAuthenticated,
		"08d-resume-unknown":   wire.ErrSessionNotFound,
	} {
		t.Run(recording, func(t *testing.T) {
			r := run(t, recording, runOpts{})
			r.prompt("hi")
			_, tc := r.turn()
			if tc.Status != wire.StatusError || tc.ErrorKind != want || tc.Error == "" || tc.Text != "" {
				t.Errorf("turn complete = %+v, want error kind %s", tc, want)
			}
		})
	}
}

// The cost cap is passed to the CLI, which stops mid-turn when it is hit. The
// recording is of the real CLI doing so.
func TestBudgetExhaustedMidTurn(t *testing.T) {
	r := run(t, "15-budget-exhausted", runOpts{cfg: brainbox.Config{Budget: brainbox.Budget{MaxCostUSD: 0.0001}}})
	argv := r.argv()
	if i := slices.Index(argv, "--max-budget-usd"); i < 0 || argv[i+1] != "0.0001" {
		t.Fatalf("the cap was not passed to the CLI: %q", argv)
	}
	r.prompt("write an essay")
	_, tc := r.turn()
	if tc.Status != wire.StatusError || tc.ErrorKind != wire.ErrBudget || !strings.Contains(tc.Error, "maximum budget") {
		t.Errorf("turn complete = %+v", tc)
	}
	// The CLI overshot its cap, and the host's own accounting notices.
	if tc.CostUSD <= 0.0001 {
		t.Errorf("recorded cost %v does not exceed the cap; the recording no longer shows an overshoot", tc.CostUSD)
	}
	ev, ok := r.next().(*brainbox.BudgetExceeded)
	if !ok || ev.Limit != brainbox.LimitCost {
		t.Errorf("event after the turn = %#v, want BudgetExceeded for cost", ev)
	}
	if _, err := r.s.Prompt(context.Background(), brainbox.Prompt{Text: "more"}); !errors.Is(err, brainbox.ErrBudgetExceeded) {
		t.Errorf("Prompt after the cap: %v", err)
	}
}

func TestFailedToolServerIsReported(t *testing.T) {
	r := run(t, "05-mcp-bad-token", runOpts{})
	r.prompt("hi")
	frames, tc := r.turn()
	errs := of[*wire.Error](frames)
	if len(errs) != 1 || errs[0].Kind != wire.ErrToolsUnavailable || errs[0].Fatal || !strings.Contains(errs[0].Message, "nt") {
		t.Errorf("error frames = %+v", errs)
	}
	if tc.Status != wire.StatusSuccess {
		t.Errorf("turn = %+v", tc)
	}
}

func startErr(t *testing.T, d *Driver, cfg brainbox.Config) *brainbox.StartError {
	t.Helper()
	cfg.Launcher = brainbox.Direct(d)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	s, err := brainbox.Start(ctx, cfg)
	if err == nil {
		_ = s.Close()
		t.Fatal("Start succeeded")
	}
	var se *brainbox.StartError
	if !errors.As(err, &se) {
		t.Fatalf("Start error %v is not a StartError", err)
	}
	return se
}

func TestStartFailures(t *testing.T) {
	t.Run("not installed", func(t *testing.T) {
		se := startErr(t, New(Options{Binary: filepath.Join(t.TempDir(), "no-such-cli")}), brainbox.Config{})
		if se.Kind != wire.ErrNotInstalled {
			t.Errorf("error = %v", se)
		}
	})
	t.Run("not logged in", func(t *testing.T) {
		d, r := fakeDriver(t, "01-text-oneshot", runOpts{env: []string{envLoggedOut + "=1"}})
		se := startErr(t, d, brainbox.Config{})
		if se.Kind != wire.ErrNotAuthenticated {
			t.Errorf("error = %v", se)
		}
		if strings.Contains(se.Message, "example.com") {
			t.Errorf("account details leaked into the error: %s", se.Message)
		}
		if _, err := os.Stat(r.pidPath); err == nil {
			t.Error("a session process was launched although the user is logged out")
		}
	})
	t.Run("session id already in use", func(t *testing.T) {
		// The CLI exits at once, before answering the handshake.
		d, _ := fakeDriver(t, "08c-session-id-in-use", runOpts{})
		se := startErr(t, d, brainbox.Config{})
		if se.Kind != wire.ErrInternal || !strings.Contains(se.Message, "did not start") {
			t.Errorf("error = %v", se)
		}
	})
	t.Run("MCP server grants that cannot be honored", func(t *testing.T) {
		tools := brainbox.NewHostTools()
		_ = tools.Register(wire.ToolSpec{Name: "chart.zoom", Description: "d"},
			func(context.Context, json.RawMessage) (any, error) { return nil, nil })
		for name, srv := range map[string]wire.MCPServer{
			"no transport":        {Name: "docs"},
			"both transports":     {Name: "docs", Command: "/bin/x", URL: "https://example.com"},
			"bad name":            {Name: "My Docs", Command: "/bin/x"},
			"shadows a host tool": {Name: "chart", Command: "/bin/x"},
		} {
			d, r := fakeDriver(t, "01-text-oneshot", runOpts{})
			se := startErr(t, d, brainbox.Config{Tools: tools, MCPServers: []wire.MCPServer{srv}})
			if se.Kind != wire.ErrUnsupported {
				t.Errorf("%s: error = %v, want kind unsupported", name, se)
			}
			if _, err := os.Stat(r.pidPath); err == nil {
				t.Errorf("%s: the CLI was launched anyway", name)
			}
		}
	})

	t.Run("tool names that collide", func(t *testing.T) {
		tools := brainbox.NewHostTools()
		h := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
		_ = tools.Register(wire.ToolSpec{Name: "host.zoom", Description: "d"}, h)
		_ = tools.Register(wire.ToolSpec{Name: "zoom", Description: "d"}, h)
		d, _ := fakeDriver(t, "01-text-oneshot", runOpts{})
		se := startErr(t, d, brainbox.Config{Tools: tools})
		if !strings.Contains(se.Message, "same name") {
			t.Errorf("error = %v", se)
		}
	})
}

func TestUnsupportedPromptFeaturesAreRefused(t *testing.T) {
	r := run(t, "01-text-oneshot", runOpts{})
	if r.s.Has(wire.CapAttachments) || r.s.Has(wire.CapStructuredOutput) {
		t.Fatal("the driver advertises a capability it does not implement")
	}
	_, err := r.s.Prompt(context.Background(), brainbox.Prompt{Text: "x", OutputSchema: json.RawMessage(`{"type":"object"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, tc := r.turn(); tc.Status != wire.StatusError || !strings.Contains(tc.Error, "structured output") {
		t.Errorf("turn = %+v", tc)
	}
	_, _ = r.s.Prompt(context.Background(), brainbox.Prompt{Text: "x", Attachments: []wire.Attachment{{MediaType: "image/png", Data: []byte{1}}}})
	if _, tc := r.turn(); tc.Status != wire.StatusError || !strings.Contains(tc.Error, "attachments") {
		t.Errorf("turn = %+v", tc)
	}
}

// The launch arguments are the security policy. These are exact on purpose.
func TestLaunchArguments(t *testing.T) {
	base := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages", "--permission-prompt-tool", "stdio", "--strict-mcp-config",
		"--setting-sources", "", "--disable-slash-commands"}

	t.Run("default gives the agent nothing", func(t *testing.T) {
		r := run(t, "01-text-oneshot", runOpts{})
		got := r.argv()
		want := append(slices.Clone(base), "--tools", "", "--session-id", r.s.Ready().Session)
		if !slices.Equal(got, want) {
			t.Errorf("argv:\n got %q\nwant %q", got, want)
		}
		for _, banned := range []string{"--dangerously-skip-permissions", "--bare", "--allowedTools", "--mcp-config", "--continue"} {
			if slices.Contains(got, banned) {
				t.Errorf("default launch passes %s", banned)
			}
		}
	})

	t.Run("host tools, model, prompt", func(t *testing.T) {
		tools := brainbox.NewHostTools()
		h := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
		for _, s := range []wire.ToolSpec{
			{Name: "chart.visible_range", Description: "d", ReadOnly: true},
			{Name: "chart.zoom", Description: "d"},
			{Name: "nt.view", Description: "d", ReadOnly: true},
			{Name: "ping", Description: "d", ReadOnly: true},
		} {
			if err := tools.Register(s, h); err != nil {
				t.Fatal(err)
			}
		}
		r := run(t, "01-text-oneshot", runOpts{tools: tools,
			cfg: brainbox.Config{Model: "haiku", SystemPrompt: "Be brief."}})
		want := append(slices.Clone(base), "--tools", "",
			"--mcp-config", `{"mcpServers":{"chart":{"name":"chart","type":"sdk"},"host":{"name":"host","type":"sdk"},"nt":{"name":"nt","type":"sdk"}}}`,
			// Only the read-only tools are pre-approved. chart.zoom is absent.
			"--allowedTools", "mcp__chart__visible_range", "mcp__host__ping", "mcp__nt__view",
			"--model", "haiku", "--append-system-prompt", "Be brief.",
			"--session-id", r.s.Ready().Session)
		if got := r.argv(); !slices.Equal(got, want) {
			t.Errorf("argv:\n got %q\nwant %q", got, want)
		}
	})

	t.Run("access categories and granted MCP servers", func(t *testing.T) {
		tools := brainbox.NewHostTools()
		h := func(context.Context, json.RawMessage) (any, error) { return nil, nil }
		if err := tools.Register(wire.ToolSpec{Name: "chart.zoom", Description: "d"}, h); err != nil {
			t.Fatal(err)
		}
		r := run(t, "01-text-oneshot", runOpts{tools: tools, cfg: brainbox.Config{
			// Given out of order and with a repeat: the launch is the same.
			// Subagents is asked for too; this driver does not enable it.
			Access: []wire.Access{wire.AccessWebSearch, wire.AccessSubagents, wire.AccessReadFiles, wire.AccessReadFiles},
			MCPServers: []wire.MCPServer{
				{Name: "docs", Command: "/usr/bin/docs-mcp", Args: []string{"--stdio"}, Env: map[string]string{"K": "v"}},
				{Name: "tracker", URL: "https://example.com/mcp", Headers: map[string]string{"X-Team": "nt"}},
			},
			Options: map[string]string{ConfigBuiltinTools: " Monitor , Read "},
		}})
		want := append(slices.Clone(base), "--tools", "Read,Grep,Glob,WebSearch,Monitor",
			"--mcp-config", `{"mcpServers":{"chart":{"name":"chart","type":"sdk"},`+
				`"docs":{"args":["--stdio"],"command":"/usr/bin/docs-mcp","env":{"K":"v"},"type":"stdio"},`+
				`"tracker":{"headers":{"X-Team":"nt"},"type":"http","url":"https://example.com/mcp"}}}`,
			"--session-id", r.s.Ready().Session)
		got := r.argv()
		if !slices.Equal(got, want) {
			t.Errorf("argv:\n got %q\nwant %q", got, want)
		}
		// Nothing from the granted servers or the CLI's own tools is
		// pre-approved: every such call asks.
		if slices.Contains(got, "--allowedTools") {
			t.Errorf("a grant pre-approved something: %q", got)
		}
		if ready := r.s.Ready(); !slices.Equal(ready.Access, []wire.Access{wire.AccessReadFiles, wire.AccessWebSearch}) || !r.s.Has(wire.CapMCPServers) {
			t.Errorf("ready access = %v, capabilities %v", ready.Access, ready.Capabilities)
		}
		// The recorded CLI offered none of those tools. The driver must say
		// so rather than let the session believe it has them.
		r.prompt("hi")
		frames, _ := r.turn()
		errs := of[*wire.Error](frames)
		if len(errs) != 1 || errs[0].Kind != wire.ErrToolsUnavailable || !strings.Contains(errs[0].Message, "Read, Grep, Glob, WebSearch, Monitor") {
			t.Errorf("error frames = %+v", errs)
		}
	})

	t.Run("resume and opted-in built-in tools", func(t *testing.T) {
		r := run(t, "01-text-oneshot", runOpts{cfg: brainbox.Config{Resume: "11111111-2222-4333-8444-555555555555",
			Options: map[string]string{ConfigBuiltinTools: "Read,Grep"}}})
		want := append(slices.Clone(base), "--tools", "Read,Grep", "--resume", "11111111-2222-4333-8444-555555555555")
		if got := r.argv(); !slices.Equal(got, want) {
			t.Errorf("argv:\n got %q\nwant %q", got, want)
		}
		if r.s.Ready().Session != "11111111-2222-4333-8444-555555555555" {
			t.Errorf("ready session = %q, want the resumed id", r.s.Ready().Session)
		}
	})
}

func TestServeMCP(t *testing.T) {
	tools, err := newToolTable([]wire.ToolSpec{
		{Name: "chart.visible_range", Title: "Range", Description: "Read the range.", ReadOnly: true},
		{Name: "chart.zoom", Description: "Zoom.", InputSchema: json.RawMessage(`{"type":"object","required":["from"]}`)},
		{Name: "nt.view", Description: "View."},
		{Name: "chart.snapshot", Description: "Snapshot.", ReadOnly: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	var called []string
	var seenToolCalls []string
	call := func(ctx context.Context, name string, args json.RawMessage) ([]wire.Content, error) {
		called = append(called, name+" "+string(args))
		if id, ok := worker.ToolCallFrom(ctx); ok {
			seenToolCalls = append(seenToolCalls, id)
		}
		switch name {
		case "chart.zoom":
			return nil, &worker.ToolError{Message: "from must be before to"}
		case "nt.view":
			return []wire.Content{{Text: "plain text"}}, nil
		case "chart.snapshot":
			return []wire.Content{{Text: "the chart"}, {Image: &wire.Image{MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G', 0, 0xff}}}}, nil
		}
		return []wire.Content{{Text: `{"from":"14:00"}`}}, nil
	}
	ask := func(server, msg string) map[string]any {
		t.Helper()
		reply := serveMCP(context.Background(), tools, server, json.RawMessage(msg), call)
		if reply == nil {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal(reply, &m); err != nil {
			t.Fatalf("reply is not JSON: %s", reply)
		}
		if m["jsonrpc"] != "2.0" {
			t.Errorf("reply = %s", reply)
		}
		return m
	}

	init := ask("chart", `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	if res := init["result"].(map[string]any); res["protocolVersion"] != "2025-11-25" || res["capabilities"].(map[string]any)["tools"] == nil {
		t.Errorf("initialize = %v", init)
	}
	if ask("chart", `{"jsonrpc":"2.0","method":"notifications/initialized"}`) != nil {
		t.Error("a notification was answered")
	}

	list := ask("chart", `{"jsonrpc":"2.0","id":"abc","method":"tools/list"}`)
	if list["id"] != "abc" {
		t.Errorf("id not echoed: %v", list["id"])
	}
	listed := list["result"].(map[string]any)["tools"].([]any)
	if len(listed) != 3 {
		t.Fatalf("server chart lists %d tools, want its own 3 and not nt's", len(listed))
	}
	first, second := listed[0].(map[string]any), listed[1].(map[string]any)
	if first["name"] != "visible_range" || first["title"] != "Range" || first["description"] != "Read the range." ||
		first["annotations"].(map[string]any)["readOnlyHint"] != true || first["inputSchema"].(map[string]any)["type"] != "object" {
		t.Errorf("first tool = %v", first)
	}
	if second["name"] != "zoom" || second["annotations"] != nil || second["inputSchema"].(map[string]any)["required"] == nil {
		t.Errorf("second tool = %v", second)
	}
	if empty := ask("nobody", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`); len(empty["result"].(map[string]any)["tools"].([]any)) != 0 {
		t.Errorf("an unknown server lists tools: %v", empty)
	}

	content := func(m map[string]any) (string, bool) {
		res := m["result"].(map[string]any)
		isErr, _ := res["isError"].(bool)
		return res["content"].([]any)[0].(map[string]any)["text"].(string), isErr
	}
	if txt, isErr := content(ask("chart", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"visible_range","arguments":{}}}`)); txt != `{"from":"14:00"}` || isErr {
		t.Errorf("object result = %q, %v", txt, isErr)
	}
	if txt, isErr := content(ask("nt", `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"view"}}`)); txt != "plain text" || isErr {
		t.Errorf("string result = %q, %v; a string must reach the model unquoted", txt, isErr)
	}
	if txt, isErr := content(ask("chart", `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"zoom","arguments":{"from":"b"}}}`)); txt != "from must be before to" || !isErr {
		t.Errorf("tool error = %q, %v", txt, isErr)
	}
	// Text and an image: an image block with base64 data and mimeType, after the text.
	snap := ask("chart", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"snapshot","arguments":{},"_meta":{"claudecode/toolUseId":"toolu_snap1"}}}`)["result"].(map[string]any)
	if blocks := snap["content"].([]any); len(blocks) != 2 ||
		!reflect.DeepEqual(blocks[0], map[string]any{"type": "text", "text": "the chart"}) ||
		!reflect.DeepEqual(blocks[1], map[string]any{"type": "image", "data": "iVBORwD/", "mimeType": "image/png"}) {
		t.Errorf("snapshot content = %v", snap["content"])
	}
	if !slices.Equal(seenToolCalls, []string{"toolu_snap1"}) {
		t.Errorf("propagated toolUseId = %q, want [\"toolu_snap1\"]", seenToolCalls)
	}
	if _, has := snap["isError"]; has {
		t.Errorf("snapshot is marked as an error: %v", snap)
	}
	// A tool that exists, but on another server, is not reachable here.
	if wrong := ask("chart", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"view"}}`); wrong["error"] == nil {
		t.Errorf("chart served nt's tool: %v", wrong)
	}
	if m := ask("chart", `{"jsonrpc":"2.0","id":6,"method":"resources/list"}`); m["error"].(map[string]any)["code"] != float64(rpcMethodNotFound) {
		t.Errorf("unknown method = %v", m)
	}
	if ask("chart", `not json`) != nil {
		t.Error("garbage was answered")
	}
	want := []string{`chart.visible_range {}`, `nt.view `, `chart.zoom {"from":"b"}`, `chart.snapshot {}`}
	if !slices.Equal(called, want) {
		t.Errorf("host calls = %q, want %q", called, want)
	}
}

func TestToolTableRejectsOverlongNames(t *testing.T) {
	if _, err := newToolTable([]wire.ToolSpec{{Name: "a." + strings.Repeat("z", 60)}}); err == nil {
		t.Error("a name longer than the CLI allows was accepted")
	}
	// The registry's own limit always fits.
	long := strings.Repeat("z", brainbox.MaxToolNameLen)
	for _, name := range []string{long, "a." + long[2:]} {
		tb, err := newToolTable([]wire.ToolSpec{{Name: name}})
		if err != nil {
			t.Errorf("%d-char name rejected: %v", len(name), err)
			continue
		}
		for cli := range tb.byCLI {
			if len(cli) > 64 {
				t.Errorf("%q maps to a %d-char CLI name", name, len(cli))
			}
		}
	}
}

// probes starts a session and returns the offline CLI runs made for it
// (`auth status`, `--version`), in the order they started.
func probes(t *testing.T, recording string, o runOpts) (*fakeRun, []string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "probes")
	o.env = append(o.env, envProbesOut+"="+path)
	r := run(t, recording, o)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ran := strings.Split(strings.TrimSpace(string(b)), "\n")
	slices.Sort(ran)
	return r, ran
}

// By default a start asks the CLI whether the user is logged in, and for its
// version. SkipAuthCheck leaves the first out, which is the slow one, and
// the version is still reported.
func TestSkipAuthCheck(t *testing.T) {
	r, ran := probes(t, "01-text-oneshot", runOpts{})
	if !slices.Equal(ran, []string{"--version", "auth status"}) {
		t.Errorf("default start ran %q", ran)
	}
	if v := r.s.Ready().HarnessVersion; v != "9.9.9" {
		t.Errorf("version = %q", v)
	}

	r, ran = probes(t, "01-text-oneshot", runOpts{skipAuth: true})
	if !slices.Equal(ran, []string{"--version"}) {
		t.Errorf("start with SkipAuthCheck ran %q", ran)
	}
	if v := r.s.Ready().HarnessVersion; v != "9.9.9" {
		t.Errorf("version = %q", v)
	}
}

// With the check skipped, a logged-out user is still told so, by the first
// turn: the recording is of the real CLI answering a prompt while logged out.
func TestSkipAuthCheckStillReportsLoggedOut(t *testing.T) {
	r := run(t, "12-not-authenticated", runOpts{skipAuth: true, env: []string{envLoggedOut + "=1"}})
	r.prompt("hi")
	_, tc := r.turn()
	if tc.Status != wire.StatusError || tc.ErrorKind != wire.ErrNotAuthenticated {
		t.Errorf("turn complete = %+v, want error kind %s", tc, wire.ErrNotAuthenticated)
	}
}

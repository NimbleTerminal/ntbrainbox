// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Package claude is the driver for the Claude Code CLI. It launches the
// user's own installed `claude` in headless mode, speaks its stream-json
// protocol, and adapts it to the frames of package wire.
//
// The driver uses whatever login the installed CLI already has. It never
// reads, stores or forwards credentials.
//
// By default the agent gets none of the CLI's built-in tools: it can only
// call the host-bridged tools the session offers, each non-read-only call
// behind an approval. See [ConfigBuiltinTools] to enable more.
package claude

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/claude/proto"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

// HarnessName is how this driver identifies itself in [wire.Ready].
const HarnessName = "claude-code"

// Options configures a [Driver]. The zero value is right for normal use.
type Options struct {
	// Binary is the CLI to run. Empty means "claude" from PATH.
	Binary string
	// Env is added to the CLI's environment, as "KEY=value".
	Env []string
	// SkipAuthCheck starts the CLI without first asking it whether the user
	// is logged in. That check is a run of `claude auth status` before
	// every session, which can take a second or more; a host that restarts
	// sessions often may prefer to skip it. A logged-out user is then
	// reported by the first turn, which ends with the error kind
	// not_authenticated, instead of by Start.
	SkipAuthCheck bool
	// StartTimeout bounds each start-up step. Zero means 45 seconds, which
	// allows for the CLI's own 30-second wait on tool servers.
	StartTimeout time.Duration
	// StopTimeout is how long to wait at each stage of shutting the CLI
	// down, and for a cancelled turn to end. Zero means 5 seconds.
	StopTimeout time.Duration
}

// Driver runs one Claude Code session. Use a new Driver for each session.
type Driver struct {
	opts  Options
	host  worker.Host
	tools *toolTable
	// builtin is the CLI's own tools this session asked for, and access the
	// categories they came from.
	builtin []string
	access  []wire.Access

	cmd     *exec.Cmd
	stdin   io.WriteCloser
	writeMu sync.Mutex
	stderr  *tailBuffer
	exited  chan struct{} // closed when the process has been reaped
	pumped  chan struct{} // closed when stdout has been read to its end

	ctx    context.Context // ends at Close
	cancel context.CancelFunc

	mu        sync.Mutex
	nextReq   int
	waiters   map[string]chan *proto.ControlResponse // our control requests
	approvals map[string]context.CancelFunc          // the CLI's permission requests
	turn      *turnState
	early     []string // errors the CLI reported before any turn
	dead      bool
	warned    bool // tools_unavailable already reported
}

type turnState struct {
	id   string
	ch   chan proto.Message
	done chan struct{} // closed when the turn stops reading ch
}

// New returns a driver.
func New(opts Options) *Driver {
	if opts.Binary == "" {
		opts.Binary = "claude"
	}
	if opts.StartTimeout <= 0 {
		opts.StartTimeout = 45 * time.Second
	}
	if opts.StopTimeout <= 0 {
		opts.StopTimeout = 5 * time.Second
	}
	return &Driver{opts: opts, waiters: map[string]chan *proto.ControlResponse{}, approvals: map[string]context.CancelFunc{}}
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.max; over > 0 {
		t.buf = t.buf[over:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return strings.TrimSpace(string(t.buf))
}

func newSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // RFC 4122 variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func (d *Driver) env() []string { return append(os.Environ(), d.opts.Env...) }

// probe runs the CLI with args and a deadline and returns its stdout. It is
// used for the quick, offline checks made before launching a session.
func (d *Driver) probe(ctx context.Context, path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = d.env()
	cmd.Stdin = nil
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.Bytes(), err
}

// Start checks that the CLI is installed and logged in, launches it, and
// waits until it is ready for a prompt.
func (d *Driver) Start(ctx context.Context, init *wire.Init, host worker.Host) (*wire.Ready, error) {
	if init.Topology != wire.TopologyDirect {
		return nil, &worker.Error{Kind: wire.ErrInternal,
			Message: "this driver supports only the direct topology so far, not " + string(init.Topology)}
	}
	path, err := exec.LookPath(d.opts.Binary)
	if err != nil {
		return nil, &worker.Error{Kind: wire.ErrNotInstalled, Message: "Claude Code is not installed: " + err.Error()}
	}

	// The version is only reported, so it is asked for while the CLI
	// starts, not before.
	versionCh := make(chan string, 1)
	go func() {
		version := ""
		if out, err := d.probe(ctx, path, "--version"); err == nil {
			version, _, _ = strings.Cut(strings.TrimSpace(string(out)), " ")
		}
		versionCh <- version
	}()

	// Not logged in? Say so now, before a session process exists. The check
	// is local. Only the loggedIn field is read; the output also holds
	// account details the driver has no business keeping.
	if !d.opts.SkipAuthCheck {
		out, _ := d.probe(ctx, path, "auth", "status")
		var auth struct {
			LoggedIn *bool `json:"loggedIn"`
		}
		if json.Unmarshal(out, &auth) == nil && auth.LoggedIn != nil && !*auth.LoggedIn {
			return nil, &worker.Error{Kind: wire.ErrNotAuthenticated,
				Message: "Claude Code is not logged in. Run `claude` and sign in, then try again."}
		}
	}

	tools, err := newToolTable(init.Tools)
	if err != nil {
		return nil, &worker.Error{Kind: wire.ErrInternal, Message: err.Error()}
	}
	sessionID, err := newSessionID()
	if err != nil {
		return nil, err
	}
	l := launch{init: init, tools: tools, sessionID: sessionID}
	args, err := l.args()
	if err != nil {
		return nil, &worker.Error{Kind: wire.ErrUnsupported, Message: err.Error()}
	}
	d.builtin, d.access = l.builtinTools()
	if init.Resume != "" {
		sessionID = init.Resume
	}

	d.host, d.tools = host, tools
	d.ctx, d.cancel = context.WithCancel(context.Background())
	d.stderr = &tailBuffer{max: 8 << 10}
	d.exited, d.pumped = make(chan struct{}), make(chan struct{})

	cmd := exec.Command(path, args...)
	cmd.Dir = init.Workspace
	cmd.Env = d.env()
	if init.Home != "" {
		cmd.Env = append(cmd.Env, "HOME="+init.Home)
	}
	if init.Tmp != "" {
		cmd.Env = append(cmd.Env, "TMPDIR="+init.Tmp)
	}
	cmd.Stderr = d.stderr
	ownProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		d.cancel()
		return nil, &worker.Error{Kind: wire.ErrInternal, Message: "could not start Claude Code: " + err.Error()}
	}
	d.cmd, d.stdin = cmd, stdin
	go d.pump(stdout)
	go func() {
		<-d.pumped // Wait closes stdout, so let the pump finish reading first
		_ = cmd.Wait()
		close(d.exited)
	}()

	// The handshake the official SDKs open with. Its answer means the CLI
	// is up and has connected to our tool servers.
	if _, err := d.control(ctx, proto.EncodeInitialize, d.opts.StartTimeout); err != nil {
		kind, msg := wire.ErrInternal, "Claude Code did not start: "+err.Error()
		if early := d.earlyErrors(); early != "" {
			msg = early
			if strings.Contains(early, "No conversation found") {
				kind = wire.ErrSessionNotFound
			}
		} else if tail := d.stderr.String(); tail != "" {
			msg += ": " + tail
		}
		_ = d.Close()
		return nil, &worker.Error{Kind: kind, Message: msg}
	}

	return &wire.Ready{
		Harness:        HarnessName,
		HarnessVersion: <-versionCh,
		Session:        sessionID,
		Model:          init.Model,
		Capabilities:   []string{wire.CapResume, wire.CapThoughts, wire.CapUsage, wire.CapMCPServers},
		Access:         d.access,
	}, nil
}

func (d *Driver) earlyErrors() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.early, "; ")
}

func (d *Driver) write(line []byte) error {
	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	_, err := d.stdin.Write(line)
	return err
}

// control sends one of our control requests and waits for the CLI's answer.
func (d *Driver) control(ctx context.Context, encode func(requestID string) []byte, timeout time.Duration) (*proto.ControlResponse, error) {
	d.mu.Lock()
	d.nextReq++
	id := "ntb_" + strconv.Itoa(d.nextReq)
	ch := make(chan *proto.ControlResponse, 1)
	d.waiters[id] = ch
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		delete(d.waiters, id)
		d.mu.Unlock()
	}()
	if err := d.write(encode(id)); err != nil {
		return nil, err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case resp := <-ch:
		if resp.Response.Subtype != proto.SubtypeSuccess {
			return resp, errors.New(resp.Response.Error)
		}
		return resp, nil
	case <-d.pumped:
		return nil, errors.New("the process exited")
	case <-timer.C:
		return nil, errors.New("timed out")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// pump reads everything the CLI writes. Control traffic is handled here;
// everything else goes to the running turn.
func (d *Driver) pump(stdout io.Reader) {
	defer close(d.pumped)
	dec := proto.NewDecoder(stdout)
	for {
		m, err := dec.Next()
		if err != nil {
			d.mu.Lock()
			d.dead = true
			d.mu.Unlock()
			return
		}
		switch m := m.(type) {
		case *proto.ControlResponse:
			d.mu.Lock()
			ch := d.waiters[m.Response.RequestID]
			d.mu.Unlock()
			if ch != nil {
				ch <- m
			}
		case *proto.ControlRequest:
			d.onControlRequest(m)
		case *proto.ControlCancel:
			d.mu.Lock()
			cancel := d.approvals[m.RequestID]
			d.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		default:
			d.toTurn(m)
		}
	}
}

func (d *Driver) toTurn(m proto.Message) {
	d.mu.Lock()
	t := d.turn
	if t == nil {
		// Nothing is running. The one thing worth keeping is an error the
		// CLI reports while starting, such as an unknown session to resume.
		if r, ok := m.(*proto.Result); ok && r.IsError {
			d.early = append(d.early, r.Errors...)
		}
		d.mu.Unlock()
		return
	}
	d.mu.Unlock()
	select {
	case t.ch <- m:
	case <-t.done:
	}
}

func (d *Driver) turnID() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.turn == nil {
		return ""
	}
	return d.turn.id
}

func (d *Driver) onControlRequest(m *proto.ControlRequest) {
	switch m.Request.Subtype {
	case proto.SubtypeMCPMessage:
		// Tool calls can take as long as the host likes; never block the pump.
		go func() {
			turn := d.turnID()
			reply := serveMCP(d.ctx, d.tools, m.Request.ServerName, m.Request.Message,
				func(ctx context.Context, name string, args json.RawMessage) ([]wire.Content, error) {
					return d.host.CallToolContent(ctx, turn, name, args)
				})
			_ = d.write(proto.EncodeMCPResponse(m.RequestID, reply))
		}()

	case proto.SubtypeCanUseTool:
		ctx, cancel := context.WithCancel(d.ctx)
		d.mu.Lock()
		d.approvals[m.RequestID] = cancel
		d.mu.Unlock()
		go func() {
			defer func() {
				cancel()
				d.mu.Lock()
				delete(d.approvals, m.RequestID)
				d.mu.Unlock()
			}()
			req := &wire.ApprovalRequest{
				Turn:     d.turnID(),
				Tool:     m.Request.ToolName,
				ToolCall: m.Request.ToolUseID,
				Args:     m.Request.Input,
				Title:    firstNonEmpty(m.Request.Title, m.Request.DisplayName),
				Reason:   firstNonEmpty(m.Request.DecisionReason, m.Request.Description),
			}
			if n, ok := d.tools.byCLI[m.Request.ToolName]; ok {
				req.Tool, req.Host = n.host, true
				if req.Title == "" || req.Title == m.Request.DisplayName {
					req.Title = firstNonEmpty(d.tools.specs[n.host].Title, req.Title)
				}
			}
			dec, err := d.host.Approve(ctx, req)
			if err != nil {
				// Withdrawn by the CLI, or the host is gone. A withdrawn
				// request must not be answered.
				return
			}
			if dec.Decision == wire.DecisionDeny {
				_ = d.write(proto.EncodePermissionDeny(m.RequestID, dec.Message))
				return
			}
			input := dec.Args
			if len(input) == 0 {
				input = m.Request.Input
			}
			_ = d.write(proto.EncodePermissionAllow(m.RequestID, input))
		}()

	default:
		_ = d.write(proto.EncodeControlError(m.RequestID, "unsupported request: "+m.Request.Subtype))
	}
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

func failed(kind wire.ErrorKind, msg string) *wire.TurnComplete {
	return &wire.TurnComplete{Status: wire.StatusError, ErrorKind: kind, Error: msg}
}

// Prompt runs one turn.
func (d *Driver) Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete {
	if len(p.Attachments) > 0 {
		return failed(wire.ErrInternal, "this driver does not support attachments yet")
	}
	if len(p.OutputSchema) > 0 {
		return failed(wire.ErrInternal, "this driver does not support structured output yet")
	}
	t := &turnState{id: p.Turn, ch: make(chan proto.Message, 64), done: make(chan struct{})}
	d.mu.Lock()
	if d.dead {
		d.mu.Unlock()
		return failed(wire.ErrInternal, "Claude Code has exited; start a new session to continue")
	}
	d.turn = t
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.turn = nil
		d.mu.Unlock()
		close(t.done)
	}()

	if err := d.write(proto.EncodeUserTurn(p.Text)); err != nil {
		return d.harnessGone()
	}

	var (
		streamed   = map[string]bool{}   // message ids whose text came as deltas
		toolNames  = map[string]string{} // tool call id -> reported name
		cancelling <-chan time.Time      // set once we have asked the CLI to stop
		cancelCtx  = ctx.Done()
	)
	for {
		select {
		case m := <-t.ch:
			if tc := d.onTurnMessage(p.Turn, m, streamed, toolNames); tc != nil {
				if ctx.Err() != nil && tc.Status == wire.StatusError && tc.ErrorKind == "" {
					tc.Status, tc.Error = wire.StatusCancelled, ""
				}
				return tc
			}

		case <-cancelCtx:
			cancelCtx = nil
			go func() { _, _ = d.control(d.ctx, proto.EncodeInterrupt, d.opts.StopTimeout) }()
			timer := time.NewTimer(d.opts.StopTimeout)
			defer timer.Stop()
			cancelling = timer.C

		case <-cancelling:
			// The CLI did not end the turn when asked. Nothing it holds can
			// be trusted to stop on its own, so stop all of it.
			d.kill()
			return &wire.TurnComplete{Status: wire.StatusCancelled}

		case <-d.pumped:
			// Drain what was already read before reporting the exit.
			select {
			case m := <-t.ch:
				if tc := d.onTurnMessage(p.Turn, m, streamed, toolNames); tc != nil {
					return tc
				}
				continue
			default:
			}
			if ctx.Err() != nil {
				return &wire.TurnComplete{Status: wire.StatusCancelled}
			}
			return d.harnessGone()
		}
	}
}

func (d *Driver) harnessGone() *wire.TurnComplete {
	msg := "Claude Code exited unexpectedly"
	if tail := d.stderr.String(); tail != "" {
		msg += ": " + tail
	}
	d.host.Emit(&wire.Error{Kind: wire.ErrInternal, Message: msg, Fatal: true})
	return failed(wire.ErrInternal, msg)
}

// toolFrameName returns the name to report for a tool call, and whether it
// is one of the host's tools.
func (d *Driver) toolFrameName(cliName string) (string, bool) {
	if n, ok := d.tools.byCLI[cliName]; ok {
		return n.host, true
	}
	return cliName, false
}

// onTurnMessage handles one CLI message during a turn. It returns the
// turn's outcome when the message ends the turn.
func (d *Driver) onTurnMessage(turn string, m proto.Message, streamed map[string]bool, toolNames map[string]string) *wire.TurnComplete {
	switch m := m.(type) {
	case *proto.SystemInit:
		// The CLI says nothing when a tool server fails or a tool name is
		// not one it knows. Say it for it, once.
		d.mu.Lock()
		first := !d.warned
		d.warned = true
		d.mu.Unlock()
		if !first {
			break
		}
		for _, s := range m.MCPServers {
			if s.Status == "failed" {
				d.host.Emit(&wire.Error{Kind: wire.ErrToolsUnavailable,
					Message: "tool server " + s.Name + " did not connect; the agent has none of its tools"})
			}
		}
		var missing []string
		for _, name := range d.builtin {
			if !slices.Contains(m.Tools, name) {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			d.host.Emit(&wire.Error{Kind: wire.ErrToolsUnavailable,
				Message: "this version of the CLI does not have the tools: " + strings.Join(missing, ", ")})
		}

	case *proto.SystemStatus:
		if m.Status == wire.PhaseRequesting {
			d.host.Emit(&wire.Status{Turn: turn, Phase: wire.PhaseRequesting})
		}

	case *proto.SystemOther:
		if m.Subtype == proto.SubtypeThinkingTokens {
			d.host.Emit(&wire.Status{Turn: turn, Phase: wire.PhaseThinking, ThinkingTokens: m.EstimatedTokens})
		}

	case *proto.StreamEvent:
		delta := m.Event.Delta
		if m.Event.Type != "content_block_delta" || delta == nil {
			break
		}
		switch {
		case delta.Type == "text_delta" && delta.Text != "":
			streamed[m.APIMessageID] = true
			d.host.Emit(&wire.TextDelta{Turn: turn, Message: m.APIMessageID, Text: delta.Text})
		case delta.Type == "thinking_delta" && delta.Thinking != "":
			d.host.Emit(&wire.ThoughtDelta{Turn: turn, Text: delta.Thinking})
		}

	case *proto.Assistant:
		for _, b := range m.Message.Content {
			switch b.Type {
			case "text":
				// Text reaches the host exactly once. If it was streamed,
				// this whole-message copy is the duplicate.
				if b.Text != "" && !streamed[m.Message.ID] {
					d.host.Emit(&wire.TextDelta{Turn: turn, Message: m.Message.ID, Text: b.Text})
				}
			case "tool_use":
				name, isHost := d.toolFrameName(b.Name)
				toolNames[b.ID] = b.Name
				d.host.Emit(&wire.Tool{Turn: turn, ID: b.ID, Name: name, Host: isHost, Phase: wire.ToolStarted, Args: b.Input})
			}
		}

	case *proto.User:
		if m.IsReplay {
			break
		}
		for _, b := range m.Message.Content {
			if b.Type != "tool_result" {
				continue
			}
			name, isHost := d.toolFrameName(toolNames[b.ToolUseID])
			d.host.Emit(&wire.Tool{Turn: turn, ID: b.ToolUseID, Name: name, Host: isHost, Phase: wire.ToolCompleted,
				Result: b.Content.Text, IsError: b.IsError})
		}

	case *proto.Result:
		return d.turnComplete(m)
	}
	return nil
}

func (d *Driver) turnComplete(r *proto.Result) *wire.TurnComplete {
	tc := &wire.TurnComplete{
		Text:       r.Result,
		CostUSD:    r.TotalCostUSD,
		DurationMS: r.DurationMS,
		Usage: &wire.Usage{
			InputTokens:      r.Usage.InputTokens,
			OutputTokens:     r.Usage.OutputTokens,
			CacheReadTokens:  r.Usage.CacheReadInputTokens,
			CacheWriteTokens: r.Usage.CacheCreationInputTokens,
		},
	}
	for _, den := range r.PermissionDenials {
		tc.Denied = append(tc.Denied, den.ToolUseID)
	}
	switch {
	case strings.HasPrefix(r.TerminalReason, "aborted"):
		tc.Status, tc.Text = wire.StatusCancelled, ""
	case r.IsError:
		// The CLI reports some failures with subtype "success"; is_error is
		// the field that tells the truth.
		tc.Status, tc.ErrorKind = wire.StatusError, wire.ErrInternal
		tc.Error = firstNonEmpty(strings.Join(r.Errors, "; "), r.Result, "the turn failed")
		tc.Text = ""
		switch {
		case r.Subtype == "error_max_budget_usd":
			tc.ErrorKind = wire.ErrBudget
			tc.Error = firstNonEmpty(strings.Join(r.Errors, "; "), "the session's spending limit was reached")
		case strings.Contains(tc.Error, "No conversation found"):
			tc.ErrorKind = wire.ErrSessionNotFound
		case r.TerminalReason == "api_error" && strings.HasPrefix(r.Result, "Not logged in"):
			tc.ErrorKind = wire.ErrNotAuthenticated
		case r.TerminalReason == "api_error":
			tc.ErrorKind = wire.ErrModel
		}
	default:
		tc.Status = wire.StatusSuccess
	}
	return tc
}

// kill stops the CLI and everything it started, at once.
func (d *Driver) kill() {
	if d.cmd != nil && d.cmd.Process != nil {
		killGroup(d.cmd)
	}
}

// Close shuts the CLI down: close its input, give it a moment to save the
// conversation, then terminate, then kill. Nothing is left running.
func (d *Driver) Close() error {
	if d.cmd == nil {
		return nil
	}
	d.cancel() // ends tool calls and approvals still in flight
	d.writeMu.Lock()
	_ = d.stdin.Close()
	d.writeMu.Unlock()
	if !d.waitExit(d.opts.StopTimeout) {
		terminateGroup(d.cmd)
		if !d.waitExit(d.opts.StopTimeout) {
			killGroup(d.cmd)
			<-d.exited
		}
	}
	// Anything the CLI left in its process group goes too.
	killGroup(d.cmd)
	return nil
}

func (d *Driver) waitExit(timeout time.Duration) bool {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-d.exited:
		return true
	case <-timer.C:
		return false
	}
}

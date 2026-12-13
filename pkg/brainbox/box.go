// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Package brainbox runs an AI agent harness as a worker and gives the host
// one way to talk to it, whichever harness it is and wherever it runs.
//
// This module is MIT-licensed and has no confinement in it: the protocol,
// the session, host tools, the worker framework, the drivers, and the
// unconfined [Direct] launcher. Running a worker inside an OS sandbox is the
// job of the parent module, nimbleterminal.dev/ntbrainbox, which is licensed
// separately and which this module never imports.
//
// A [Session] speaks the frame protocol of package wire to a worker. A
// driver (package worker, and the drivers directory) adapts one harness to
// that protocol. A [Launcher] decides where the worker runs: [Direct] runs
// the driver in the host process with no sandbox; the parent module's
// launchers run it inside one. Host code is the same in every case.
//
// Tools that need host state or credentials are registered in a [HostTools]
// and run in the host process; the worker only ever sees their descriptions
// and results.
package brainbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// DefaultCloseGrace is how long Close waits for a worker to shut down
// cleanly before killing it.
const DefaultCloseGrace = 5 * time.Second

// Config describes a session.
type Config struct {
	// Launcher decides where the worker runs. Required.
	Launcher Launcher
	// Workspace is the directory the agent works in.
	Workspace string
	// Home and Tmp are per-session scratch directories for a confined
	// worker. Leave empty for a direct session.
	Home, Tmp string
	// Model names the model in the harness's vocabulary. Empty means the
	// harness's default.
	Model string
	// SystemPrompt is appended to the harness's own system prompt.
	SystemPrompt string
	// Resume continues the conversation with this id (a [wire.Ready]
	// Session from an earlier session) instead of starting a new one.
	Resume string
	// Tools are the host-bridged tools the agent may call. Nil means none.
	Tools *HostTools
	// Access grants the harness use of its own tools, by category. Empty
	// means none, which is the default: the agent can then only do what the
	// host's tools let it. In a direct session, write_files and
	// run_commands give the agent the user's own rights, limited only by
	// approvals.
	Access []wire.Access
	// MCPServers grants external MCP servers to the agent.
	MCPServers []wire.MCPServer
	// Options are driver-specific settings, passed through untouched.
	Options map[string]string
	// Approve, when set, answers approval requests. When nil they arrive
	// on Events and are answered with Decide.
	Approve ApprovalHandler
	// Observer, when set, sees every frame in both directions.
	Observer Observer
	// Budget limits what the session may spend and do. The zero value sets
	// no limits.
	Budget Budget
	// CloseGrace overrides [DefaultCloseGrace].
	CloseGrace time.Duration
}

// StartError is why a session could not start.
type StartError struct {
	Kind    wire.ErrorKind
	Message string
}

func (e *StartError) Error() string { return "brainbox: " + string(e.Kind) + ": " + e.Message }

// Exit is the last value on [Session.Events]: the worker is gone. It is
// never sent on the wire.
type Exit struct {
	// Expected is true when the exit followed Close.
	Expected bool
	// Err is how the worker ended, if not cleanly.
	Err error
}

// FrameType returns "exit".
func (*Exit) FrameType() string { return "exit" }

// ErrClosed is returned by Session methods after the worker has gone.
var ErrClosed = errors.New("brainbox: session is closed")

// Prompt is one thing said to the agent.
type Prompt struct {
	Text        string
	Attachments []wire.Attachment
	// OutputSchema, when set, asks for a final answer matching this JSON
	// Schema. Check the worker's capabilities first.
	OutputSchema json.RawMessage
	// OnlyTools, when non-nil, narrows the host tools offered for this turn
	// to the named ones; an empty, non-nil slice offers none. Fewer tools
	// means less for the model to read and less it can do. It needs the
	// tool_selection capability: without it Prompt returns ErrUnsupported
	// rather than run the turn with every tool.
	OnlyTools []string
}

// ErrUnsupported is returned when the worker lacks a capability the call
// depends on and running without it would be less safe than not running.
var ErrUnsupported = errors.New("brainbox: not supported by this worker")

// Session is one conversation with an agent worker. It belongs to the
// process that started it and is never moved or shared.
type Session struct {
	cfg    Config
	worker Worker
	conn   *wire.Conn
	ready  wire.Ready

	ctx    context.Context // ends when the session does
	cancel context.CancelFunc
	events chan wire.Frame
	quit   chan struct{} // closed when events should no longer be delivered
	done   chan struct{} // closed when the read loop has finished

	mu        sync.Mutex
	meter     *meter
	nextTurn  int
	approvals map[string]*wire.ApprovalRequest // awaiting a decision
	allowed   map[string]bool                  // tools allowed for the session
	grants    []hostGrant                      // host tool approvals not yet used
	closing   bool

	closeOnce sync.Once
	quitOnce  sync.Once
}

// Start launches a worker and waits for it to be ready. ctx bounds the
// start-up only. On failure the worker is gone and the error is a
// [*StartError] when the worker said why.
func Start(ctx context.Context, cfg Config) (*Session, error) {
	if cfg.Launcher == nil {
		return nil, errors.New("brainbox: Config.Launcher is required")
	}
	w, err := cfg.Launcher.Launch(ctx)
	if err != nil {
		return nil, fmt.Errorf("brainbox: launch: %w", err)
	}
	s := &Session{
		cfg:       cfg,
		worker:    w,
		conn:      wire.NewConn(w),
		events:    make(chan wire.Frame, 256),
		quit:      make(chan struct{}),
		done:      make(chan struct{}),
		approvals: make(map[string]*wire.ApprovalRequest),
		allowed:   make(map[string]bool),
		meter:     newMeter(cfg.Budget, time.Now()),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())

	init := &wire.Init{
		Protocol:     wire.ProtocolVersion,
		Topology:     cfg.Launcher.Topology(),
		Workspace:    cfg.Workspace,
		Home:         cfg.Home,
		Tmp:          cfg.Tmp,
		Model:        cfg.Model,
		SystemPrompt: cfg.SystemPrompt,
		Resume:       cfg.Resume,
		Tools:        cfg.Tools.Specs(),
		Access:       cfg.Access,
		MCPServers:   cfg.MCPServers,
		MaxCostUSD:   cfg.Budget.MaxCostUSD,
		Config:       cfg.Options,
	}
	if d, ok := w.(WorkerDirs); ok {
		workspace, home, tmp := d.Dirs()
		if workspace != "" {
			init.Workspace = workspace
		}
		if home != "" {
			init.Home = home
		}
		if tmp != "" {
			init.Tmp = tmp
		}
	}
	abort := func(err error) (*Session, error) {
		s.cancel()
		w.Kill()
		// A worker that died before it was ready usually said why on its
		// way out. Without that the caller has only "it exited".
		if werr := w.Wait(); werr != nil {
			var typed *StartError
			if !errors.As(err, &typed) {
				err = fmt.Errorf("%w (%v)", err, werr)
			}
		}
		return nil, err
	}

	// The handshake runs on its own goroutine so ctx can interrupt it.
	hs := make(chan error, 1)
	go func() { hs <- s.handshake(init) }()
	select {
	case err := <-hs:
		if err != nil {
			return abort(err)
		}
	case <-ctx.Done():
		w.Kill()
		<-hs
		return abort(ctx.Err())
	}
	go s.readLoop()
	return s, nil
}

func (s *Session) handshake(init *wire.Init) error {
	if err := s.write(init); err != nil {
		return fmt.Errorf("brainbox: worker did not accept init: %w", err)
	}
	for {
		f, err := s.conn.Read()
		if err != nil {
			return fmt.Errorf("brainbox: worker exited before it was ready: %w", err)
		}
		s.observe(FromWorker, f)
		switch f := f.(type) {
		case *wire.Ready:
			if f.Protocol != wire.ProtocolVersion {
				return &StartError{Kind: wire.ErrProtocol,
					Message: fmt.Sprintf("worker speaks protocol %d, host speaks %d", f.Protocol, wire.ProtocolVersion)}
			}
			s.ready = *f
			return nil
		case *wire.Error:
			return &StartError{Kind: f.Kind, Message: f.Message}
		}
		// Anything else before ready is ignored.
	}
}

// Ready returns what the worker reported when it started: the harness, its
// version, the conversation id and its capabilities.
func (s *Session) Ready() wire.Ready { return s.ready }

// Has reports whether the worker listed a capability.
func (s *Session) Has(capability string) bool {
	for _, c := range s.ready.Capabilities {
		if c == capability {
			return true
		}
	}
	return false
}

// Events delivers everything the worker reports, in order: status, text and
// thought deltas, tool progress, approval requests (when no ApprovalHandler
// is set), turn completions and errors, as wire frames. The last value is an
// [*Exit], after which the channel is closed.
//
// Events must be drained. A session whose events are not read stops making
// progress once its buffer fills.
func (s *Session) Events() <-chan wire.Frame { return s.events }

func (s *Session) observe(dir Direction, f wire.Frame) {
	if s.cfg.Observer != nil {
		s.cfg.Observer.Frame(dir, f)
	}
}

func (s *Session) write(f wire.Frame) error {
	s.observe(ToWorker, f)
	return s.conn.Write(f)
}

func (s *Session) alive() error {
	select {
	case <-s.done:
		return ErrClosed
	default:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return ErrClosed
	}
	return nil
}

// Prompt starts a turn and returns its id. It returns once the prompt is
// handed to the worker; the turn's progress and its [*wire.TurnComplete]
// arrive on Events. Only one turn runs at a time: a prompt sent during a
// turn completes at once with error kind busy.
func (s *Session) Prompt(ctx context.Context, p Prompt) (turn string, err error) {
	if err := s.alive(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var only *[]string
	if p.OnlyTools != nil {
		if !s.Has(wire.CapToolSelection) {
			return "", fmt.Errorf("%w: per-turn tool selection", ErrUnsupported)
		}
		only = &p.OnlyTools
	}
	s.mu.Lock()
	if limit, ok := s.meter.admit(); !ok {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: %s", ErrBudgetExceeded, limit)
	}
	s.nextTurn++
	turn = "t" + strconv.Itoa(s.nextTurn)
	s.meter.stats.Turns++
	s.meter.turnStart[turn] = time.Now()
	if d := s.cfg.Budget.MaxTurnTime; d > 0 {
		s.meter.turnTimer[turn] = time.AfterFunc(d, func() { s.overBudget(turn, LimitTurnTime) })
	}
	s.mu.Unlock()
	err = s.write(&wire.Prompt{Turn: turn, Text: p.Text, Attachments: p.Attachments, OutputSchema: p.OutputSchema, Tools: only})
	if err != nil {
		return "", fmt.Errorf("brainbox: send prompt: %w", err)
	}
	return turn, nil
}

// overBudget cancels a running turn that has hit a limit. The matching
// BudgetExceeded event is delivered by the read loop, just before the
// turn's TurnComplete, so events stay in order.
func (s *Session) overBudget(turn, limit string) {
	s.mu.Lock()
	first := s.meter.trip(turn, limit)
	s.mu.Unlock()
	if first {
		_ = s.write(&wire.Cancel{Turn: turn})
	}
}

// Stats returns the session's totals so far. It may be called at any time,
// including after the session has closed.
func (s *Session) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.meter.snapshot()
}

// Cancel aborts a turn. The turn still ends with a [*wire.TurnComplete],
// with status cancelled. Cancelling a turn that has already ended does
// nothing.
func (s *Session) Cancel(turn string) error {
	if err := s.alive(); err != nil {
		return err
	}
	return s.write(&wire.Cancel{Turn: turn})
}

// ErrNoSuchApproval is returned by Decide for an id that is not awaiting a
// decision: never asked, already answered, or withdrawn.
var ErrNoSuchApproval = errors.New("brainbox: no approval request with that id is pending")

// Decide answers the approval request with the given id. A decision of
// allow for the session is remembered here, in the host process: later
// requests for the same tool in this session are allowed without being
// delivered. Nothing is written to the harness's own settings.
//
// For a host tool, an allow is also what lets the call run. The session runs
// a tool that is not read-only only against an allow it gave for that tool
// and those arguments (d.Args when set, otherwise the request's), once, in
// the turn that asked. A worker that requests the tool without one is
// refused, and [Stats.HostToolsRefused] counts it.
func (s *Session) Decide(id string, d wire.ApprovalDecision) error {
	if err := s.alive(); err != nil {
		return err
	}
	switch d.Decision {
	case wire.DecisionAllowOnce, wire.DecisionAllowSession, wire.DecisionDeny:
	default:
		return fmt.Errorf("brainbox: %q is not a decision", d.Decision)
	}
	s.mu.Lock()
	req := s.approvals[id]
	delete(s.approvals, id)
	if req != nil {
		if d.Decision == wire.DecisionDeny {
			s.meter.stats.ApprovalsDenied++
		} else {
			s.meter.stats.ApprovalsAllowed++
			if d.Basis == wire.BasisTrust || d.Basis == wire.BasisAllowList {
				s.meter.stats.ApprovalsAuto++
			}
		}
		if d.Decision == wire.DecisionAllowSession {
			s.allowed[req.Tool] = true
		}
		if d.Decision != wire.DecisionDeny {
			s.grantLocked(req, d.Args)
		}
	}
	s.mu.Unlock()
	if req == nil {
		return ErrNoSuchApproval
	}
	d.ID = id
	return s.write(&d)
}

func (s *Session) deliver(f wire.Frame) {
	select {
	case s.events <- f:
	case <-s.quit:
	}
}

func (s *Session) readLoop() {
	var readErr error
	defer func() {
		s.cancel()
		werr := s.worker.Wait()
		s.mu.Lock()
		expected := s.closing
		s.meter.stopTimers()
		s.mu.Unlock()
		exit := &Exit{Expected: expected}
		if !expected {
			exit.Err = werr
			if exit.Err == nil && readErr != nil && !errors.Is(readErr, io.EOF) {
				exit.Err = readErr
			}
		}
		s.observe(Local, exit)
		s.deliver(exit)
		close(s.events)
		close(s.done)
	}()
	for {
		f, err := s.conn.Read()
		if err != nil {
			readErr = err
			// The stream is gone; make sure the worker is too.
			s.worker.Kill()
			return
		}
		s.observe(FromWorker, f)
		switch f := f.(type) {
		case *wire.HostToolRequest:
			// Decided here, in order with the approvals and the end of the
			// turn, not on the goroutine that runs the tool.
			args, ok := s.admitHostTool(f)
			if !ok {
				_ = s.write(&wire.HostToolResponse{ID: f.ID,
					Error: fmt.Sprintf("tool %q was not approved for this call", f.Name)})
				break
			}
			s.mu.Lock()
			s.meter.stats.HostToolCalls++
			s.mu.Unlock()
			go s.runHostTool(f, args)
		case *wire.Tool:
			s.onTool(f)
		case *wire.TurnComplete:
			s.onTurnComplete(f)
		case *wire.ApprovalRequest:
			s.onApprovalRequest(f)
		case *wire.ApprovalCancel:
			s.mu.Lock()
			_, pending := s.approvals[f.ID]
			delete(s.approvals, f.ID)
			if pending {
				s.meter.stats.ApprovalsWithdrawn++
			}
			s.mu.Unlock()
			if pending && s.cfg.Approve == nil {
				s.deliver(f)
			}
		case *wire.Ready:
			// A second ready is meaningless; drop it.
		default:
			s.deliver(f)
		}
	}
}

func (s *Session) onTool(f *wire.Tool) {
	over := false
	s.mu.Lock()
	switch f.Phase {
	case wire.ToolStarted:
		over = s.meter.toolStarted(f)
	case wire.ToolCompleted:
		if f.IsError {
			s.meter.stats.ToolErrors++
		}
	}
	s.mu.Unlock()
	s.deliver(f)
	if over {
		s.overBudget(f.Turn, LimitToolCalls)
	}
}

func (s *Session) onTurnComplete(tc *wire.TurnComplete) {
	s.mu.Lock()
	tripped, costReached := s.meter.turnDone(tc, time.Now())
	// An approval is for a call in the turn that asked for it.
	s.grants = nil
	s.mu.Unlock()
	if tripped != "" {
		s.local(&BudgetExceeded{Turn: tc.Turn, Limit: tripped, Cancelled: true})
	}
	s.deliver(tc)
	if costReached {
		s.local(&BudgetExceeded{Turn: tc.Turn, Limit: LimitCost})
	}
}

// local delivers an event the session produced itself.
func (s *Session) local(f wire.Frame) {
	s.observe(Local, f)
	s.deliver(f)
}

func (s *Session) runHostTool(req *wire.HostToolRequest, args json.RawMessage) {
	resp := &wire.HostToolResponse{ID: req.ID}
	ctx := WithCall(s.ctx, CallInfo{ToolCall: req.ToolCall, Turn: req.Turn})
	result, err := s.cfg.Tools.CallContent(ctx, req.Name, args)
	if err != nil {
		resp.Error = err.Error()
	} else {
		resp.Result, resp.Content = result.JSON, result.Content
	}
	_ = s.write(resp)
}

func (s *Session) onApprovalRequest(req *wire.ApprovalRequest) {
	s.mu.Lock()
	auto := s.allowed[req.Tool]
	s.meter.stats.ApprovalsRequested++
	if auto {
		s.meter.stats.ApprovalsAuto++
		s.meter.stats.ApprovalsAllowed++
		s.grantLocked(req, nil)
	} else {
		s.approvals[req.ID] = req
	}
	s.mu.Unlock()
	switch {
	case auto:
		_ = s.write(&wire.ApprovalDecision{ID: req.ID, Decision: wire.DecisionAllowOnce, Basis: wire.BasisPolicy})
	case s.cfg.Approve != nil:
		go func() {
			d := s.cfg.Approve(s.ctx, req)
			// Decide reports ErrNoSuchApproval if the request was withdrawn
			// meanwhile, which is the right outcome.
			_ = s.Decide(req.ID, d)
		}()
	default:
		s.deliver(req)
	}
}

// Close ends the session: it asks the worker to shut down, waits up to the
// close grace period, then kills whatever is left. It returns once the
// worker is gone. Close is safe to call more than once and from any
// goroutine.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closing = true
		s.mu.Unlock()
		s.observe(ToWorker, &wire.Close{})
		_ = s.conn.Write(&wire.Close{})

		grace := s.cfg.CloseGrace
		if grace <= 0 {
			grace = DefaultCloseGrace
		}
		timer := time.NewTimer(grace)
		defer timer.Stop()
		select {
		case <-s.done:
		case <-timer.C:
		}
		// Nobody need read events any more, and nothing may be left running.
		s.quitOnce.Do(func() { close(s.quit) })
		s.worker.Kill()
		<-s.done
		_ = s.worker.Close()
	})
	return nil
}

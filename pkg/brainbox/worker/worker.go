// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Package worker is the worker side of the protocol in package wire. A
// [Driver] adapts one agent harness; [Serve] runs a driver against a frame
// stream and takes care of framing, turn bookkeeping, cancellation and the
// request/response correlation of host tools and approvals.
//
// The same driver runs unchanged in-process (an unconfined session) or as
// the main loop of a worker binary whose stream is file descriptor 3 inside
// a sandbox.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// Driver adapts one agent harness to the protocol.
type Driver interface {
	// Start brings the harness up. host stays valid until Close returns. To
	// report why the harness cannot start, return an [*Error].
	Start(ctx context.Context, init *wire.Init, host Host) (*wire.Ready, error)
	// Prompt runs one turn and returns its outcome. ctx is cancelled when
	// the host cancels the turn; the driver must then stop the harness's
	// work, clean up anything the turn started, and return. Serve fills in
	// Turn, and sets a status of cancelled when ctx was cancelled and the
	// driver left Status empty. Serve never runs two turns at once.
	Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete
	// Close shuts the harness down and releases everything Start acquired.
	Close() error
}

// Host is what a driver uses to talk back to the host.
type Host interface {
	// Emit sends a notification frame: Status, ThoughtDelta, TextDelta,
	// Tool or Error. It never blocks.
	Emit(f wire.Frame)
	// CallTool runs a host-bridged tool and waits for its result. A tool
	// that failed returns a [*ToolError]. The host refuses a tool that is
	// not read-only unless Approve allowed this call first, with these
	// arguments or the ones the decision replaced them with; [ToolGate]
	// does both in the right order.
	CallTool(ctx context.Context, turn, name string, args json.RawMessage) (json.RawMessage, error)
	// CallToolContent is CallTool for a driver whose harness can show
	// images to the model. It returns the result as content blocks: a
	// JSON result becomes one text block (a string as itself, anything
	// else as its JSON text), and a tool that returned images gets them.
	CallToolContent(ctx context.Context, turn, name string, args json.RawMessage) ([]wire.Content, error)
	// Approve asks for sign-off and waits for the decision. req.ID is
	// assigned by the host. If ctx ends first, the request is withdrawn.
	Approve(ctx context.Context, req *wire.ApprovalRequest) (*wire.ApprovalDecision, error)
}

// Error is a typed failure a driver returns from Start.
type Error struct {
	Kind    wire.ErrorKind
	Message string
}

func (e *Error) Error() string { return string(e.Kind) + ": " + e.Message }

// ToolError is a host tool reporting that it failed. Message is meant for
// the model.
type ToolError struct{ Message string }

func (e *ToolError) Error() string { return e.Message }

// ErrHostGone is returned by Host calls once the stream to the host is closed.
var ErrHostGone = errors.New("worker: host connection closed")

type toolCallKey struct{}

// WithToolCall attaches the model's tool-call id to ctx for [Host.CallTool]
// and [Host.CallToolContent], which copy it onto [wire.HostToolRequest.ToolCall].
func WithToolCall(ctx context.Context, callID string) context.Context {
	if callID == "" {
		return ctx
	}
	return context.WithValue(ctx, toolCallKey{}, callID)
}

// ToolCallFrom returns the tool-call id attached by [WithToolCall].
func ToolCallFrom(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(toolCallKey{}).(string)
	return id, ok && id != ""
}

// outbox is an unbounded queue drained by one writer goroutine, so nothing
// that sends a frame can block on a slow or stalled host.
type outbox struct {
	conn *wire.Conn
	mu   sync.Mutex
	cond *sync.Cond
	q    []wire.Frame
	done bool
	wg   sync.WaitGroup
}

func newOutbox(conn *wire.Conn) *outbox {
	o := &outbox{conn: conn}
	o.cond = sync.NewCond(&o.mu)
	o.wg.Add(1)
	go o.run()
	return o
}

func (o *outbox) send(f wire.Frame) {
	o.mu.Lock()
	if !o.done {
		o.q = append(o.q, f)
		o.cond.Signal()
	}
	o.mu.Unlock()
}

func (o *outbox) run() {
	defer o.wg.Done()
	for {
		o.mu.Lock()
		for len(o.q) == 0 && !o.done {
			o.cond.Wait()
		}
		if len(o.q) == 0 {
			o.mu.Unlock()
			return
		}
		f := o.q[0]
		o.q = o.q[1:]
		o.mu.Unlock()
		if err := o.conn.Write(f); err != nil {
			o.mu.Lock()
			o.done, o.q = true, nil
			o.mu.Unlock()
			return
		}
	}
}

// close stops accepting frames and waits for the queued ones to be written.
func (o *outbox) close() {
	o.mu.Lock()
	o.done = true
	o.cond.Signal()
	o.mu.Unlock()
	o.wg.Wait()
}

type server struct {
	out *outbox

	mu      sync.Mutex
	nextID  int
	pending map[string]chan wire.Frame // correlation id -> waiter
	gone    chan struct{}              // closed when the host stream ends
}

func (s *server) Emit(f wire.Frame) {
	switch f.(type) {
	case *wire.Status, *wire.ThoughtDelta, *wire.TextDelta, *wire.Tool, *wire.Error:
		s.out.send(f)
	}
}

func (s *server) register(prefix string) (string, chan wire.Frame) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	id := prefix + strconv.Itoa(s.nextID)
	ch := make(chan wire.Frame, 1)
	s.pending[id] = ch
	return id, ch
}

func (s *server) forget(id string) {
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
}

func (s *server) deliver(id string, f wire.Frame) {
	s.mu.Lock()
	ch := s.pending[id]
	delete(s.pending, id)
	s.mu.Unlock()
	if ch != nil {
		ch <- f
	}
}

func (s *server) callTool(ctx context.Context, turn, name string, args json.RawMessage) (*wire.HostToolResponse, error) {
	id, ch := s.register("h")
	callID, _ := ToolCallFrom(ctx)
	s.out.send(&wire.HostToolRequest{ID: id, Turn: turn, ToolCall: callID, Name: name, Args: args})
	select {
	case f := <-ch:
		resp := f.(*wire.HostToolResponse)
		if resp.Error != "" {
			return nil, &ToolError{Message: resp.Error}
		}
		return resp, nil
	case <-ctx.Done():
		s.forget(id)
		return nil, ctx.Err()
	case <-s.gone:
		s.forget(id)
		return nil, ErrHostGone
	}
}

func (s *server) CallTool(ctx context.Context, turn, name string, args json.RawMessage) (json.RawMessage, error) {
	resp, err := s.callTool(ctx, turn, name, args)
	if err != nil {
		return nil, err
	}
	if len(resp.Content) > 0 {
		// A driver that cannot show images gets the text and placeholders.
		return json.Marshal(wire.ContentText(resp.Content))
	}
	return resp.Result, nil
}

func (s *server) CallToolContent(ctx context.Context, turn, name string, args json.RawMessage) ([]wire.Content, error) {
	resp, err := s.callTool(ctx, turn, name, args)
	if err != nil {
		return nil, err
	}
	if len(resp.Content) > 0 {
		return resp.Content, nil
	}
	return []wire.Content{{Text: ResultText(resp.Result)}}, nil
}

// ResultText is how a JSON tool result reaches a model that reads text: a
// string result as that text, anything else as its JSON.
func ResultText(result json.RawMessage) string {
	var s string
	if json.Unmarshal(result, &s) == nil {
		return s
	}
	return string(result)
}

func (s *server) Approve(ctx context.Context, req *wire.ApprovalRequest) (*wire.ApprovalDecision, error) {
	id, ch := s.register("a")
	r := *req
	r.ID = id
	s.out.send(&r)
	select {
	case f := <-ch:
		return f.(*wire.ApprovalDecision), nil
	case <-ctx.Done():
		s.forget(id)
		s.out.send(&wire.ApprovalCancel{ID: id})
		return nil, ctx.Err()
	case <-s.gone:
		s.forget(id)
		return nil, ErrHostGone
	}
}

// Serve runs d against the frame stream rw until the host sends Close, the
// stream ends, or ctx is done. It always calls d.Close once Start has
// succeeded. It returns nil for a clean shutdown and for the host simply
// going away.
func Serve(ctx context.Context, rw io.ReadWriter, d Driver) error {
	conn := wire.NewConn(rw)
	s := &server{out: newOutbox(conn), pending: make(map[string]chan wire.Frame), gone: make(chan struct{})}
	defer s.out.close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// Read frames on their own goroutine so the loop below can also watch ctx.
	type read struct {
		f   wire.Frame
		err error
	}
	frames := make(chan read)
	go func() {
		defer close(s.gone)
		for {
			f, err := conn.Read()
			select {
			case frames <- read{f, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	next := func() (wire.Frame, error) {
		select {
		case r := <-frames:
			return r.f, r.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	fail := func(kind wire.ErrorKind, msg string) error {
		s.out.send(&wire.Error{Kind: kind, Message: msg, Fatal: true})
		return fmt.Errorf("worker: %s: %s", kind, msg)
	}

	f, err := next()
	if err != nil {
		return nil
	}
	init, ok := f.(*wire.Init)
	if !ok {
		return fail(wire.ErrProtocol, "first frame must be init, got "+f.FrameType())
	}
	if init.Protocol != wire.ProtocolVersion {
		return fail(wire.ErrProtocol, fmt.Sprintf("host speaks protocol %d, worker speaks %d", init.Protocol, wire.ProtocolVersion))
	}
	ready, err := d.Start(ctx, init, s)
	if err != nil {
		var de *Error
		if errors.As(err, &de) {
			return fail(de.Kind, de.Message)
		}
		return fail(wire.ErrInternal, err.Error())
	}
	ready.Protocol = wire.ProtocolVersion
	s.out.send(ready)

	var (
		turnMu     sync.Mutex
		turnID     string
		turnCancel context.CancelFunc
		turnDone   chan struct{}
	)
	stopTurn := func() {
		turnMu.Lock()
		c, done := turnCancel, turnDone
		turnMu.Unlock()
		if c != nil {
			c()
			<-done
		}
	}
	defer func() {
		stopTurn()
		_ = d.Close()
	}()

	for {
		f, err := next()
		if err != nil {
			return nil
		}
		switch f := f.(type) {
		case *wire.Prompt:
			turnMu.Lock()
			if turnCancel != nil {
				turnMu.Unlock()
				s.out.send(&wire.TurnComplete{Turn: f.Turn, Status: wire.StatusError, ErrorKind: wire.ErrBusy,
					Error: "a turn is already running"})
				continue
			}
			tctx, tcancel := context.WithCancel(ctx)
			done := make(chan struct{})
			turnID, turnCancel, turnDone = f.Turn, tcancel, done
			turnMu.Unlock()
			go func() {
				defer close(done)
				tc := runTurn(tctx, d, f)
				tcancel()
				turnMu.Lock()
				turnID, turnCancel, turnDone = "", nil, nil
				turnMu.Unlock()
				s.out.send(tc)
			}()

		case *wire.Cancel:
			turnMu.Lock()
			if turnCancel != nil && turnID == f.Turn {
				turnCancel()
			}
			turnMu.Unlock()

		case *wire.HostToolResponse:
			s.deliver(f.ID, f)
		case *wire.ApprovalDecision:
			s.deliver(f.ID, f)

		case *wire.Close:
			return nil

		case *wire.Unknown:
			if f.Err != nil {
				s.out.send(&wire.Error{Kind: wire.ErrProtocol, Message: "unreadable frame: " + f.Err.Error()})
			}
			// A frame type from a newer protocol is ignored.

		default:
			s.out.send(&wire.Error{Kind: wire.ErrProtocol, Message: "unexpected frame " + f.FrameType()})
		}
	}
}

// runTurn calls the driver and makes sure the result is a well-formed
// TurnComplete even if the driver panics or returns nil.
func runTurn(ctx context.Context, d Driver, p *wire.Prompt) (tc *wire.TurnComplete) {
	defer func() {
		if r := recover(); r != nil {
			tc = &wire.TurnComplete{Status: wire.StatusError, ErrorKind: wire.ErrInternal, Error: fmt.Sprint("driver panic: ", r)}
		}
		if tc == nil {
			tc = &wire.TurnComplete{Status: wire.StatusError, ErrorKind: wire.ErrInternal, Error: "driver returned no result"}
		}
		tc.Turn = p.Turn
		if tc.Status == "" {
			if ctx.Err() != nil {
				tc.Status = wire.StatusCancelled
			} else {
				tc.Status = wire.StatusSuccess
			}
		}
	}()
	return d.Prompt(ctx, p)
}

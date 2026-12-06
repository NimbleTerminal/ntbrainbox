// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"context"
	"errors"
	"fmt"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// ErrTurnCancelled is returned by [Session.Ask] for a turn that was cancelled
// by something other than the caller's context, such as a budget limit.
var ErrTurnCancelled = errors.New("brainbox: turn was cancelled")

// TurnError is returned by [Session.Ask] for a turn that ended with status
// error.
type TurnError struct {
	Kind    wire.ErrorKind
	Message string
}

func (e *TurnError) Error() string {
	if e.Kind == "" {
		return "brainbox: turn failed: " + e.Message
	}
	return "brainbox: turn failed: " + string(e.Kind) + ": " + e.Message
}

// Ask runs one turn to its end and returns its [*wire.TurnComplete], whose
// Text is the final assistant text. It is [Session.Prompt] followed by
// reading [Session.Events] until that turn completes, for a host that wants
// an answer and not the progress.
//
// When ctx is done during the turn, Ask cancels the turn, waits for it to
// end and returns ctx.Err(). A turn that ended with status error returns a
// [*TurnError], and one cancelled for another reason returns
// [ErrTurnCancelled]; in each of these cases the TurnComplete is returned as
// well. If the worker goes before the turn ends, the error wraps [ErrClosed].
//
// Ask reads Events itself and discards everything but the end of its turn,
// so nothing else may read Events while it runs. Approval requests are among
// what it discards: a session whose tools need approval must set
// Config.ApprovalHandler, or the turn waits for a decision that never comes.
func (s *Session) Ask(ctx context.Context, p Prompt) (*wire.TurnComplete, error) {
	turn, err := s.Prompt(ctx, p)
	if err != nil {
		return nil, err
	}
	done := ctx.Done()
	for {
		select {
		case <-done:
			// Ask for the turn to stop, once, and keep reading until the
			// worker says it has. A failure here means the session is going,
			// which the events below report.
			done = nil
			_ = s.Cancel(turn)
		case f, ok := <-s.events:
			if !ok {
				return nil, ErrClosed
			}
			switch f := f.(type) {
			case *Exit:
				if f.Err != nil {
					return nil, fmt.Errorf("%w: %v", ErrClosed, f.Err)
				}
				return nil, ErrClosed
			case *wire.TurnComplete:
				if f.Turn != turn {
					continue
				}
				switch f.Status {
				case wire.StatusError:
					return f, &TurnError{Kind: f.ErrorKind, Message: f.Error}
				case wire.StatusCancelled:
					if err := ctx.Err(); err != nil {
						return f, err
					}
					return f, ErrTurnCancelled
				}
				return f, nil
			}
		}
	}
}

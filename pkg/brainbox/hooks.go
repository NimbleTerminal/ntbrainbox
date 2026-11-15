// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"context"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// ApprovalHandler decides an approval request. The session fills in the
// decision's ID. ctx ends if the request is withdrawn or the session closes;
// the handler's answer is then discarded.
//
// A session with no ApprovalHandler delivers each [*wire.ApprovalRequest] on
// [Session.Events], to be answered with [Session.Decide]. That is the shape
// an interactive UI wants. A handler suits policy code and tests.
type ApprovalHandler func(ctx context.Context, req *wire.ApprovalRequest) wire.ApprovalDecision

// DenyAll is an [ApprovalHandler] that refuses everything.
func DenyAll(context.Context, *wire.ApprovalRequest) wire.ApprovalDecision {
	return wire.ApprovalDecision{Decision: wire.DecisionDeny, Message: "This action is not permitted here."}
}

// Direction says which way a frame travelled.
type Direction int

// Directions.
const (
	ToWorker Direction = iota
	FromWorker
	// Local marks an event the session produced itself and never put on
	// the wire: [*BudgetExceeded] and [*Exit].
	Local
)

// Observer sees every frame a session sends and receives, for logging and
// telemetry. Frame is called synchronously on the session's goroutines, so
// it must be quick and must not call back into the session. The frame must
// not be modified.
type Observer interface {
	Frame(dir Direction, f wire.Frame)
}

// Observers returns an Observer that passes each frame to all of the given
// ones, in order. Nil entries are skipped.
func Observers(list ...Observer) Observer {
	return ObserverFunc(func(dir Direction, f wire.Frame) {
		for _, o := range list {
			if o != nil {
				o.Frame(dir, f)
			}
		}
	})
}

// ObserverFunc adapts a function to [Observer].
type ObserverFunc func(dir Direction, f wire.Frame)

// Frame calls fn.
func (fn ObserverFunc) Frame(dir Direction, f wire.Frame) { fn(dir, f) }

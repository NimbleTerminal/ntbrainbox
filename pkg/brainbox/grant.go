// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// ToolGrant gives one external client access to named application tools.
// Write tools require an explicit allow-once decision from the application.
// The transport is responsible for authenticating the client.
type ToolGrant struct {
	tools    *HostTools
	offered  map[string]wire.ToolSpec
	approve  ApprovalHandler
	observer Observer
	ctx      context.Context
	cancel   context.CancelFunc
	dispatch sync.RWMutex
	next     atomic.Uint64
}

// NewToolGrant fixes the tool allowlist for the lifetime of a grant.
func NewToolGrant(tools *HostTools, names []string, approve ApprovalHandler, observer Observer) (*ToolGrant, error) {
	offered := make(map[string]wire.ToolSpec, len(names))
	for _, name := range names {
		spec, ok := tools.Lookup(name)
		if !ok {
			return nil, fmt.Errorf("unknown tool %q", name)
		}
		offered[name] = spec
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &ToolGrant{tools: tools, offered: offered, approve: approve, observer: observer, ctx: ctx, cancel: cancel}, nil
}

func (g *ToolGrant) record(f wire.Frame) {
	if g.observer != nil {
		g.observer.Frame(Local, f)
	}
}

// Close withdraws pending approvals and waits for any dispatched handler.
// Handlers and observers must not synchronously close their own grant.
func (g *ToolGrant) Close() {
	g.cancel()
	g.dispatch.Lock()
	g.dispatch.Unlock()
}

// Call runs one offered tool and records the decision and outcome.
func (g *ToolGrant) Call(ctx context.Context, name string, args json.RawMessage) (result ToolResult, err error) {
	spec, ok := g.offered[name]
	if !ok {
		return result, fmt.Errorf("tool %q was not granted", name)
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(g.ctx, cancel)
	defer func() { stop(); cancel() }()
	id := strconv.FormatUint(g.next.Add(1), 10)
	args = bytes.Clone(args)
	g.record(&wire.Tool{ID: id, Name: name, Host: true, Phase: wire.ToolStarted, Args: args})
	defer func() {
		resText := string(result.JSON)
		if len(result.Content) > 0 {
			resText = wire.ContentText(result.Content)
		}
		f := &wire.Tool{ID: id, Name: name, Host: true, Phase: wire.ToolCompleted, Result: resText}
		if err != nil {
			f.IsError = true
			f.Result = err.Error()
		}
		g.record(f)
	}()
	if g.ctx.Err() != nil {
		return result, errors.New("tool grant closed")
	}
	if !spec.ReadOnly {
		ask := &wire.ApprovalRequest{ID: id, ToolCall: id, Tool: name, Title: spec.Title, Host: true, Args: bytes.Clone(args)}
		g.record(ask)
		d := wire.ApprovalDecision{Decision: wire.DecisionDeny}
		if g.approve != nil {
			d = g.approve(ctx, ask)
		}
		if ctx.Err() != nil || g.ctx.Err() != nil {
			g.record(&wire.ApprovalCancel{ID: id})
			return result, errors.New("approval withdrawn")
		}
		d.ID = id
		if d.Decision != wire.DecisionAllowOnce {
			d.Decision = wire.DecisionDeny
		}
		g.record(&d)
		if d.Decision == wire.DecisionDeny {
			return result, errors.New("application denied the action")
		}
		if len(d.Args) > 0 {
			args = bytes.Clone(d.Args)
		}
	}
	g.dispatch.RLock()
	defer g.dispatch.RUnlock()
	if g.ctx.Err() != nil {
		return result, errors.New("tool grant closed")
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	return g.tools.CallContent(WithCall(ctx, CallInfo{ToolCall: id}), name, args)
}

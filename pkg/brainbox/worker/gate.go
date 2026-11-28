// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"context"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// ToolGate is the one path by which an agent loop running inside a driver
// reaches the host's tools. A driver for an engine that runs its own loop (a
// model library, as opposed to somebody else's agent program) registers each
// host tool with the engine as a function that calls [ToolGate.Call].
//
// Every such driver then behaves the same: a tool that is not read-only asks
// for approval before it runs, the host sees each call start and finish, and
// a refusal or failure goes back to the model as the call's result so that
// it can respond to it. Use one ToolGate per turn.
type ToolGate struct {
	Host Host
	Turn string

	mu     sync.Mutex
	next   int
	denied []string
}

// ToolOutcome is what a gated call gives back to the model.
type ToolOutcome struct {
	// Text is the result for the model to read: the tool's output, or the
	// reason it was refused or failed.
	Text string
	// Content holds text and image blocks when called through
	// [ToolGate.CallContent].
	Content []wire.Content
	// IsError is true when the call was refused or failed.
	IsError bool
}

// Call runs one host tool call on behalf of the model. callID identifies the
// call in the frames the host sees; pass "" if the engine supplies none and
// one is made up. args is the arguments object as the model wrote it.
//
// The returned error is non-nil only when the turn cannot go on: it was
// cancelled or the host is gone. Everything else, including a denial, a
// failed tool and arguments that are not JSON, is an outcome for the model.
func (g *ToolGate) Call(ctx context.Context, spec wire.ToolSpec, callID string, args json.RawMessage) (ToolOutcome, error) {
	return g.call(ctx, spec, callID, args, false)
}

// CallContent is [ToolGate.Call] for an engine that can show image blocks in
// tool results. On success [ToolOutcome.Content] holds the text and image
// blocks and [ToolOutcome.Text] holds their flattened text (which is also
// what the completed [wire.Tool] notification carries).
func (g *ToolGate) CallContent(ctx context.Context, spec wire.ToolSpec, callID string, args json.RawMessage) (ToolOutcome, error) {
	return g.call(ctx, spec, callID, args, true)
}

func (g *ToolGate) call(ctx context.Context, spec wire.ToolSpec, callID string, args json.RawMessage, wantContent bool) (ToolOutcome, error) {
	if callID == "" {
		g.mu.Lock()
		g.next++
		callID = "call_" + strconv.Itoa(g.next)
		g.mu.Unlock()
	}
	if len(strings.TrimSpace(string(args))) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		// Not reported as a started call: nothing was attempted.
		return ToolOutcome{Text: "the arguments were not valid JSON", IsError: true}, nil
	}
	h := g.Host
	h.Emit(&wire.Tool{Turn: g.Turn, ID: callID, Name: spec.Name, Host: true, Phase: wire.ToolStarted, Args: args})
	finish := func(text string, content []wire.Content, isErr bool) ToolOutcome {
		h.Emit(&wire.Tool{Turn: g.Turn, ID: callID, Name: spec.Name, Host: true, Phase: wire.ToolCompleted, Result: text, IsError: isErr})
		return ToolOutcome{Text: text, Content: content, IsError: isErr}
	}

	if !spec.ReadOnly {
		dec, err := h.Approve(ctx, &wire.ApprovalRequest{Turn: g.Turn, Tool: spec.Name, Host: true,
			ToolCall: callID, Args: args, Title: spec.Title})
		if err != nil {
			finish("the request for approval was withdrawn", nil, true)
			return ToolOutcome{}, err
		}
		if dec.Decision == wire.DecisionDeny {
			g.mu.Lock()
			g.denied = append(g.denied, callID)
			g.mu.Unlock()
			msg := dec.Message
			if msg == "" {
				msg = "The user declined this action."
			}
			return finish(msg, nil, true), nil
		}
		if len(dec.Args) > 0 {
			args = dec.Args
		}
	}

	callCtx := WithToolCall(ctx, callID)
	if wantContent {
		content, err := h.CallToolContent(callCtx, g.Turn, spec.Name, args)
		if err != nil {
			var te *ToolError
			if errors.As(err, &te) {
				return finish(te.Message, nil, true), nil
			}
			finish("the tool call was interrupted", nil, true)
			return ToolOutcome{}, err
		}
		return finish(wire.ContentText(content), content, false), nil
	}

	result, err := h.CallTool(callCtx, g.Turn, spec.Name, args)
	if err != nil {
		var te *ToolError
		if errors.As(err, &te) {
			return finish(te.Message, nil, true), nil
		}
		finish("the tool call was interrupted", nil, true)
		return ToolOutcome{}, err
	}
	// A string result reaches the model as that text, anything else as JSON.
	return finish(ResultText(result), nil, false), nil
}

// Denied returns the ids of the calls that were refused approval, for
// [wire.TurnComplete.Denied].
func (g *ToolGate) Denied() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.denied...)
}

var modelToolNameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// ModelToolNames maps host tool names onto names a model can be offered.
// Model APIs and tool-call syntaxes allow letters, digits, underscores and
// dashes but no dot, so "chart.zoom" is offered as "chart__zoom". It returns
// an error if a name cannot be offered or if two tools would collide.
func ModelToolNames(specs []wire.ToolSpec) (map[string]string, error) {
	out := make(map[string]string, len(specs))
	taken := map[string]string{}
	for _, spec := range specs {
		name := strings.ReplaceAll(spec.Name, ".", "__")
		if !modelToolNameRE.MatchString(name) {
			return nil, fmt.Errorf("tool name %q cannot be offered to a model", spec.Name)
		}
		if other, dup := taken[name]; dup {
			return nil, fmt.Errorf("tools %q and %q would have the same name for the model", other, spec.Name)
		}
		taken[name] = spec.Name
		out[spec.Name] = name
	}
	return out, nil
}

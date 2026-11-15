// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Package fantasy is the driver for agents built on Charm's Fantasy library
// (charm.land/fantasy). Unlike a driver that launches someone else's agent
// CLI, this one is the agent: Fantasy's loop runs in the worker, against
// whatever model the application supplies, and the only tools it has are the
// host-bridged ones.
//
// It is a separate module from brainbox because Fantasy brings a large
// dependency graph (every provider's SDK) that a session with another driver
// should not have to carry.
//
// The package shares its name with the library it drives; import one of them
// under another name.
package fantasy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	charm "charm.land/fantasy"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

// HarnessName is how this driver identifies itself in [wire.Ready].
const HarnessName = "fantasy"

// DefaultMaxSteps is how many model requests one turn may make before the
// driver stops it. Each round of tool calls is a step.
const DefaultMaxSteps = 32

// Options configures a [Driver].
type Options struct {
	// Model is the language model the agent runs on. Required. The
	// application builds it with whichever Fantasy provider it likes, which
	// is also where any API key is supplied: the driver never sees one.
	Model charm.LanguageModel
	// MaxSteps overrides [DefaultMaxSteps].
	MaxSteps int
	// MaxOutputTokens caps each model response. Zero leaves it to the model.
	MaxOutputTokens int64
}

// Driver runs one conversation. Use a new Driver for each session.
type Driver struct {
	opts   Options
	host   worker.Host
	system string
	tools  []*hostTool

	// history is the conversation so far, as Fantasy messages. Only Prompt
	// touches it, and Serve never runs two prompts at once.
	history []charm.Message
}

// New returns a driver.
func New(opts Options) *Driver {
	if opts.MaxSteps <= 0 {
		opts.MaxSteps = DefaultMaxSteps
	}
	return &Driver{opts: opts}
}

// hostTool is one host-bridged tool as the model sees it.
type hostTool struct {
	spec   wire.ToolSpec
	name   string // the model-facing name
	params map[string]any
	req    []string
}

var modelToolNameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// modelToolName turns a host tool name into one a model API accepts: those
// allow letters, digits, underscores and dashes, but no dot.
func modelToolName(host string) string { return strings.ReplaceAll(host, ".", "__") }

func newHostTool(spec wire.ToolSpec) (*hostTool, error) {
	t := &hostTool{spec: spec, name: modelToolName(spec.Name), params: map[string]any{}}
	if !modelToolNameRE.MatchString(t.name) {
		return nil, fmt.Errorf("tool name %q cannot be offered to a model", spec.Name)
	}
	if len(spec.InputSchema) > 0 {
		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(spec.InputSchema, &schema); err != nil {
			return nil, fmt.Errorf("tool %q: input schema: %w", spec.Name, err)
		}
		if schema.Properties != nil {
			t.params = schema.Properties
		}
		t.req = schema.Required
	}
	return t, nil
}

func unsupported(format string, args ...any) error {
	return &worker.Error{Kind: wire.ErrUnsupported, Message: fmt.Sprintf(format, args...)}
}

// Start checks that the session asks only for what this driver can do. It
// makes no model request.
func (d *Driver) Start(_ context.Context, init *wire.Init, host worker.Host) (*wire.Ready, error) {
	if d.opts.Model == nil {
		return nil, &worker.Error{Kind: wire.ErrInternal, Message: "the fantasy driver was given no model"}
	}
	if init.Resume != "" {
		return nil, unsupported("the fantasy driver keeps its conversation in memory and cannot resume one")
	}
	if len(init.MCPServers) > 0 {
		return nil, unsupported("the fantasy driver cannot connect to external MCP servers yet")
	}
	if init.Model != "" && init.Model != d.opts.Model.Model() {
		return nil, unsupported("the session asks for model %q but the driver was built with %q; the model is chosen when the driver is created",
			init.Model, d.opts.Model.Model())
	}
	seen := map[string]string{}
	for _, spec := range init.Tools {
		t, err := newHostTool(spec)
		if err != nil {
			return nil, unsupported("%v", err)
		}
		if other, dup := seen[t.name]; dup {
			return nil, unsupported("tools %q and %q would have the same name for the model", other, spec.Name)
		}
		seen[t.name] = spec.Name
		d.tools = append(d.tools, t)
	}
	d.host, d.system = host, init.SystemPrompt

	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return &wire.Ready{
		Harness: HarnessName,
		Model:   d.opts.Model.Provider() + "/" + d.opts.Model.Model(),
		// An id for logs. It cannot be resumed, and resume is not among the
		// capabilities.
		Session:      hex.EncodeToString(id[:]),
		Capabilities: []string{wire.CapThoughts, wire.CapUsage, wire.CapToolSelection},
		// This harness has no tools of its own, so whatever access the host
		// granted, none is enabled. The agent can do only what the host's
		// tools let it.
	}, nil
}

// turnTool is a host tool bound to one turn. It implements charm.AgentTool.
type turnTool struct {
	*hostTool
	d    *Driver
	turn string

	mu     *sync.Mutex
	denied *[]string
}

func (t *turnTool) Info() charm.ToolInfo {
	return charm.ToolInfo{Name: t.name, Description: t.spec.Description, Parameters: t.params, Required: t.req}
}

func (*turnTool) ProviderOptions() charm.ProviderOptions   { return nil }
func (*turnTool) SetProviderOptions(charm.ProviderOptions) {}

// Run is called by Fantasy's loop when the model calls the tool. A tool that
// is not read-only asks for approval first. The outcome goes back to the
// model as the tool's result, so a refusal or failure is something it can
// read and react to.
func (t *turnTool) Run(ctx context.Context, call charm.ToolCall) (charm.ToolResponse, error) {
	args := json.RawMessage(call.Input)
	if len(strings.TrimSpace(call.Input)) == 0 {
		args = json.RawMessage(`{}`)
	}
	if !json.Valid(args) {
		// Not reported as a started call: nothing was attempted.
		return charm.NewTextErrorResponse("the arguments were not valid JSON"), nil
	}
	h := t.d.host
	h.Emit(&wire.Tool{Turn: t.turn, ID: call.ID, Name: t.spec.Name, Host: true, Phase: wire.ToolStarted, Args: args})
	finish := func(result string, isErr bool) (charm.ToolResponse, error) {
		h.Emit(&wire.Tool{Turn: t.turn, ID: call.ID, Name: t.spec.Name, Host: true, Phase: wire.ToolCompleted, Result: result, IsError: isErr})
		if isErr {
			return charm.NewTextErrorResponse(result), nil
		}
		return charm.NewTextResponse(result), nil
	}

	if !t.spec.ReadOnly {
		dec, err := h.Approve(ctx, &wire.ApprovalRequest{Turn: t.turn, Tool: t.spec.Name, Host: true,
			ToolCall: call.ID, Args: args, Title: t.spec.Title})
		if err != nil {
			_, _ = finish("the request for approval was withdrawn", true)
			return charm.ToolResponse{}, err
		}
		if dec.Decision == wire.DecisionDeny {
			t.mu.Lock()
			*t.denied = append(*t.denied, call.ID)
			t.mu.Unlock()
			msg := dec.Message
			if msg == "" {
				msg = "The user declined this action."
			}
			return finish(msg, true)
		}
		if len(dec.Args) > 0 {
			args = dec.Args
		}
	}

	result, err := h.CallTool(ctx, t.turn, t.spec.Name, args)
	if err != nil {
		var te *worker.ToolError
		if errors.As(err, &te) {
			return finish(te.Message, true)
		}
		_, _ = finish("the tool call was interrupted", true)
		return charm.ToolResponse{}, err
	}
	// A string result reaches the model as that text, anything else as JSON.
	text := string(result)
	var s string
	if json.Unmarshal(result, &s) == nil {
		text = s
	}
	return finish(text, false)
}

func failed(kind wire.ErrorKind, msg string) *wire.TurnComplete {
	return &wire.TurnComplete{Status: wire.StatusError, ErrorKind: kind, Error: msg}
}

// Prompt runs one turn of Fantasy's agent loop.
func (d *Driver) Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete {
	if len(p.Attachments) > 0 {
		return failed(wire.ErrUnsupported, "the fantasy driver does not support attachments yet")
	}
	if len(p.OutputSchema) > 0 {
		return failed(wire.ErrUnsupported, "the fantasy driver does not support structured output yet")
	}

	// The agent is built per turn with exactly the tools offered this turn.
	var (
		mu     sync.Mutex
		denied []string
		tools  []charm.AgentTool
	)
	for _, t := range d.tools {
		if p.Tools != nil && !slices.Contains(*p.Tools, t.spec.Name) {
			continue
		}
		tools = append(tools, &turnTool{hostTool: t, d: d, turn: p.Turn, mu: &mu, denied: &denied})
	}
	opts := []charm.AgentOption{charm.WithStopConditions(charm.StepCountIs(d.opts.MaxSteps))}
	if d.system != "" {
		opts = append(opts, charm.WithSystemPrompt(d.system))
	}
	if len(tools) > 0 {
		opts = append(opts, charm.WithTools(tools...))
	}
	if d.opts.MaxOutputTokens > 0 {
		opts = append(opts, charm.WithMaxOutputTokens(d.opts.MaxOutputTokens))
	}
	agent := charm.NewAgent(d.opts.Model, opts...)

	result, err := agent.Stream(ctx, charm.AgentStreamCall{
		Prompt:   p.Text,
		Messages: slices.Clone(d.history),
		OnStepStart: func(int) error {
			d.host.Emit(&wire.Status{Turn: p.Turn, Phase: wire.PhaseRequesting})
			return nil
		},
		OnTextDelta: func(id, text string) error {
			if text != "" {
				d.host.Emit(&wire.TextDelta{Turn: p.Turn, Message: id, Text: text})
			}
			return nil
		},
		OnReasoningDelta: func(_, text string) error {
			if text != "" {
				d.host.Emit(&wire.ThoughtDelta{Turn: p.Turn, Text: text})
			}
			return nil
		},
	})
	if ctx.Err() != nil {
		// A cancelled turn leaves the conversation as it was before it.
		return &wire.TurnComplete{Status: wire.StatusCancelled, Denied: denied}
	}
	if err != nil {
		return &wire.TurnComplete{Status: wire.StatusError, ErrorKind: wire.ErrModel, Error: err.Error(), Denied: denied}
	}
	if result == nil {
		return failed(wire.ErrInternal, "the agent returned no result")
	}

	// Remember the turn: the user's message, then everything the agent said
	// and every tool exchange, so the next turn continues from here.
	d.history = append(d.history, charm.NewUserMessage(p.Text))
	for _, step := range result.Steps {
		d.history = append(d.history, step.Messages...)
	}

	u := result.TotalUsage
	return &wire.TurnComplete{
		Status: wire.StatusSuccess,
		Text:   result.Response.Content.Text(),
		Usage: &wire.Usage{
			InputTokens:      u.InputTokens,
			OutputTokens:     u.OutputTokens,
			CacheReadTokens:  u.CacheReadTokens,
			CacheWriteTokens: u.CacheCreationTokens,
		},
		// No cost: Fantasy reports tokens, not money.
		Denied: denied,
	}
}

// Close has nothing to release: the driver owns no process and no connection.
func (d *Driver) Close() error { return nil }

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
	"fmt"
	"slices"
	"strings"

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
	// ToolImages passes image blocks returned by host tools to the model as
	// media tool responses instead of flattening them to text placeholders.
	// Leave false when using a Fantasy provider whose adapter ignores media
	// tool outputs.
	ToolImages bool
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

func newHostTool(spec wire.ToolSpec, name string) (*hostTool, error) {
	t := &hostTool{spec: spec, name: name, params: map[string]any{}}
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
	names, err := worker.ModelToolNames(init.Tools)
	if err != nil {
		return nil, unsupported("%v", err)
	}
	for _, spec := range init.Tools {
		t, err := newHostTool(spec, names[spec.Name])
		if err != nil {
			return nil, unsupported("%v", err)
		}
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
		Capabilities: []string{wire.CapThoughts, wire.CapUsage, wire.CapToolSelection, wire.CapAttachments},
		// This harness has no tools of its own, so whatever access the host
		// granted, none is enabled. The agent can do only what the host's
		// tools let it.
	}, nil
}

// turnTool is a host tool bound to one turn. It implements charm.AgentTool.
type turnTool struct {
	*hostTool
	gate       *worker.ToolGate
	toolImages bool
}

func (t *turnTool) Info() charm.ToolInfo {
	return charm.ToolInfo{Name: t.name, Description: t.spec.Description, Parameters: t.params, Required: t.req}
}

func (*turnTool) ProviderOptions() charm.ProviderOptions   { return nil }
func (*turnTool) SetProviderOptions(charm.ProviderOptions) {}

// Run is called by Fantasy's loop when the model calls the tool. The gate
// asks for approval where needed and reports the call to the host; a refusal
// or failure goes back to the model as the tool's result.
func (t *turnTool) Run(ctx context.Context, call charm.ToolCall) (charm.ToolResponse, error) {
	if t.toolImages {
		out, err := t.gate.CallContent(ctx, t.spec, call.ID, json.RawMessage(call.Input))
		if err != nil {
			return charm.ToolResponse{}, err
		}
		if out.IsError {
			return charm.NewTextErrorResponse(out.Text), nil
		}
		return contentToolResponse(out), nil
	}
	out, err := t.gate.Call(ctx, t.spec, call.ID, json.RawMessage(call.Input))
	if err != nil {
		return charm.ToolResponse{}, err
	}
	if out.IsError {
		return charm.NewTextErrorResponse(out.Text), nil
	}
	return charm.NewTextResponse(out.Text), nil
}

// contentToolResponse packs a tool outcome into Fantasy's single-image
// ToolResponse. Any extra images past the first become text placeholders so
// the model still hears about them.
func contentToolResponse(out worker.ToolOutcome) charm.ToolResponse {
	var first *wire.Image
	var parts []string
	for _, c := range out.Content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
		if c.Image != nil {
			if first == nil {
				first = c.Image
			} else {
				parts = append(parts, fmt.Sprintf("[additional image omitted: %s, %d bytes]", c.Image.MediaType, len(c.Image.Data)))
			}
		}
	}
	text := strings.Join(parts, "\n")
	if first == nil {
		if text == "" {
			text = out.Text
		}
		return charm.NewTextResponse(text)
	}
	return charm.ToolResponse{
		Type:      "image",
		Content:   text,
		Data:      first.Data,
		MediaType: first.MediaType,
	}
}

func failed(kind wire.ErrorKind, msg string) *wire.TurnComplete {
	return &wire.TurnComplete{Status: wire.StatusError, ErrorKind: kind, Error: msg}
}

// Prompt runs one turn of Fantasy's agent loop.
func (d *Driver) Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete {
	if len(p.OutputSchema) > 0 {
		return failed(wire.ErrUnsupported, "the fantasy driver does not support structured output yet")
	}
	var files []charm.FilePart
	for _, a := range p.Attachments {
		if a.MediaType == "" || len(a.Data) == 0 {
			return failed(wire.ErrProtocol, "attachment requires media_type and data")
		}
		files = append(files, charm.FilePart{Filename: a.Name, Data: a.Data, MediaType: a.MediaType})
	}

	// The agent is built per turn with exactly the tools offered this turn.
	gate := &worker.ToolGate{Host: d.host, Turn: p.Turn}
	var tools []charm.AgentTool
	for _, t := range d.tools {
		if p.Tools != nil && !slices.Contains(*p.Tools, t.spec.Name) {
			continue
		}
		tools = append(tools, &turnTool{hostTool: t, gate: gate, toolImages: d.opts.ToolImages})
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
		Files:    files,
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
		return &wire.TurnComplete{Status: wire.StatusCancelled, Denied: gate.Denied()}
	}
	if err != nil {
		return &wire.TurnComplete{Status: wire.StatusError, ErrorKind: wire.ErrModel, Error: err.Error(), Denied: gate.Denied()}
	}
	if result == nil {
		return failed(wire.ErrInternal, "the agent returned no result")
	}

	// Remember the turn: the user's message, then everything the agent said
	// and every tool exchange, so the next turn continues from here.
	d.history = append(d.history, charm.NewUserMessage(p.Text, files...))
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
		Denied: gate.Denied(),
	}
}

// Close has nothing to release: the driver owns no process and no connection.
func (d *Driver) Close() error { return nil }

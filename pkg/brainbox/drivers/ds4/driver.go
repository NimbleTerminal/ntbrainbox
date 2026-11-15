// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Package ds4 is the driver for the ds4 local inference engine, through
// ds4go (github.com/NimbleMarkets/ds4go). The model runs on this machine, in
// the worker's own process: there is no API, no key and no network.
//
// The agent loop is ds4go's own tool loop, which knows each model family's
// prompt and tool-call syntax. This driver gives that loop the host-bridged
// tools and reports what it does. It is the pattern for any engine that
// brings its own loop: register each host tool as a function that calls
// worker.ToolGate, and translate the engine's stream into frames.
//
// It is a separate module from brainbox so that ds4go's dependencies stay
// out of sessions that use another driver.
//
// The package shares its name with ds4go's own package; import one of them
// under another name.
package ds4

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	ds4go "github.com/NimbleMarkets/ds4go"
	"github.com/NimbleMarkets/ds4go/dsml"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

// HarnessName is how this driver identifies itself in [wire.Ready].
const HarnessName = "ds4"

// Defaults for [Options].
const (
	// DefaultContextSize is the session context, in tokens.
	DefaultContextSize = 32768
	// DefaultMaxRounds is how many assistant turns one prompt may take:
	// each round of tool calls is one, and so is the final answer.
	DefaultMaxRounds = 16
	// DefaultMaxTokens caps each assistant turn.
	DefaultMaxTokens = 4096
)

// Options configures a [Driver].
type Options struct {
	// Engine is the loaded model. Required. The application opens it, and
	// closes it when it is done with every session: loading a model is slow
	// and takes a great deal of memory, so one engine serves many sessions.
	// The driver creates and closes only its own session on it.
	Engine *ds4go.Engine
	// ContextSize overrides [DefaultContextSize].
	ContextSize int
	// ThinkMode sets how much the model reasons before answering. The zero
	// value is ds4go.ThinkNone: answer directly, with no reasoning pass.
	ThinkMode ds4go.ThinkMode
	// MaxRounds overrides [DefaultMaxRounds].
	MaxRounds int
	// Generate sets sampling for each assistant turn. A zero MaxTokens means
	// [DefaultMaxTokens]. Its Context, StopOnEOS and ThinkMode are set by the
	// driver: the turn's own context, stop at end of answer, and ThinkMode
	// above.
	Generate ds4go.GenerateOptions
	// CompleteFunc replaces generation with a function, as ds4go.ToolLoop
	// allows. It is for tests and for scripted runs on ds4go's mock engine.
	CompleteFunc func(prompt *ds4go.Tokens, opts ds4go.GenerateOptions) (string, error)
}

// Driver runs one conversation on a ds4 engine. Use a new Driver for each
// session; they may share an Engine.
type Driver struct {
	opts    Options
	host    worker.Host
	system  string
	tools   []hostTool
	session *ds4go.Session
	// replay is ds4go's record of the exact tool-call text the model
	// sampled, kept for the whole conversation so that earlier turns are
	// rendered back to the model exactly as it wrote them.
	replay *dsml.ReplayStore

	// history is the conversation so far. Only Prompt touches it, and
	// Serve never runs two prompts at once.
	history []ds4go.ChatMessage
}

type hostTool struct {
	spec wire.ToolSpec
	name string // the name the model is given
}

// New returns a driver.
func New(opts Options) *Driver {
	if opts.ContextSize <= 0 {
		opts.ContextSize = DefaultContextSize
	}
	if opts.MaxRounds <= 0 {
		opts.MaxRounds = DefaultMaxRounds
	}
	if opts.Generate.MaxTokens <= 0 {
		opts.Generate.MaxTokens = DefaultMaxTokens
	}
	return &Driver{opts: opts}
}

func unsupported(format string, args ...any) error {
	return &worker.Error{Kind: wire.ErrUnsupported, Message: fmt.Sprintf(format, args...)}
}

// Start opens a session on the engine. It generates nothing.
func (d *Driver) Start(_ context.Context, init *wire.Init, host worker.Host) (*wire.Ready, error) {
	if d.opts.Engine == nil {
		return nil, &worker.Error{Kind: wire.ErrInternal, Message: "the ds4 driver was given no engine"}
	}
	if init.Resume != "" {
		return nil, unsupported("the ds4 driver keeps its conversation in memory and cannot resume one")
	}
	if len(init.MCPServers) > 0 {
		return nil, unsupported("the ds4 driver cannot connect to external MCP servers yet")
	}
	model := d.opts.Engine.ModelName()
	if init.Model != "" && init.Model != model {
		return nil, unsupported("the session asks for model %q but the engine has %q loaded; the model is chosen when the engine is opened", init.Model, model)
	}
	names, err := worker.ModelToolNames(init.Tools)
	if err != nil {
		return nil, unsupported("%v", err)
	}
	for _, spec := range init.Tools {
		d.tools = append(d.tools, hostTool{spec: spec, name: names[spec.Name]})
	}
	session, err := d.opts.Engine.NewSession(d.opts.ContextSize)
	if err != nil {
		return nil, &worker.Error{Kind: wire.ErrInternal, Message: "ds4 session: " + err.Error()}
	}
	d.session, d.host, d.system = session, host, init.SystemPrompt
	d.replay = dsml.NewReplayStore(100000)

	var id [8]byte
	if _, err := rand.Read(id[:]); err != nil {
		session.Close()
		return nil, err
	}
	return &wire.Ready{
		Harness: HarnessName,
		Model:   model,
		// An id for logs. It cannot be resumed.
		Session:      hex.EncodeToString(id[:]),
		Capabilities: []string{wire.CapThoughts, wire.CapToolSelection},
		// The engine has no tools of its own, so no access category is
		// enabled whatever the host granted. It reports no token counts.
	}, nil
}

func failed(kind wire.ErrorKind, msg string) *wire.TurnComplete {
	return &wire.TurnComplete{Status: wire.StatusError, ErrorKind: kind, Error: msg}
}

// registry builds the tools offered for one turn. Each is a function that
// goes through the gate, so approval and reporting are the same as for
// every other driver.
func (d *Driver) registry(gate *worker.ToolGate, only *[]string) (*ds4go.ToolRegistry, error) {
	reg := ds4go.NewToolRegistry()
	reg.SetReplayStore(d.replay)
	for _, t := range d.tools {
		if only != nil && !slices.Contains(*only, t.spec.Name) {
			continue
		}
		params := t.spec.InputSchema
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		err := reg.RegisterFunc(ds4go.ToolSchema{Name: t.name, Description: t.spec.Description, Parameters: params},
			func(ctx context.Context, args json.RawMessage) (string, error) {
				out, err := gate.Call(ctx, t.spec, "", args)
				if err != nil {
					// Only a cancelled turn or a lost host: stop the loop.
					return "", err
				}
				if out.IsError {
					// ds4go ends the whole run on a tool error, so a refusal
					// or failure is handed to the model as text it can read
					// and respond to instead.
					return "Error: " + out.Text, nil
				}
				return out.Text, nil
			})
		if err != nil {
			return nil, err
		}
	}
	return reg, nil
}

// Prompt runs one turn of ds4go's tool loop.
func (d *Driver) Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete {
	if len(p.Attachments) > 0 {
		return failed(wire.ErrUnsupported, "the ds4 driver does not support attachments yet")
	}
	if len(p.OutputSchema) > 0 {
		return failed(wire.ErrUnsupported, "the ds4 driver does not support structured output yet")
	}
	gate := &worker.ToolGate{Host: d.host, Turn: p.Turn}
	reg, err := d.registry(gate, p.Tools)
	if err != nil {
		return failed(wire.ErrInternal, err.Error())
	}

	gen := d.opts.Generate
	gen.Context = ctx
	// A turn ends when the model says it is done, and stop detection has to
	// use the same think mode the prompt is rendered with.
	gen.StopOnEOS = true
	gen.ThinkMode = d.opts.ThinkMode
	loop := ds4go.ToolLoop{
		Engine:       d.opts.Engine,
		Session:      d.session,
		Tools:        reg,
		ThinkMode:    d.opts.ThinkMode,
		Thinking:     d.opts.Engine.ThinkModeEnabled(d.opts.ThinkMode),
		CompleteFunc: d.opts.CompleteFunc,
	}
	streamed := false
	d.host.Emit(&wire.Status{Turn: p.Turn, Phase: wire.PhaseRequesting})
	result, err := loop.Run(ds4go.ToolLoopOptions{
		System:    d.system,
		History:   append(slices.Clone(d.history), ds4go.ChatMessage{Role: "user", Content: p.Text}),
		Generate:  gen,
		MaxRounds: d.opts.MaxRounds,
		OnStreamEvent: func(ev dsml.StreamEvent) {
			switch ev.Type {
			case dsml.EventContentDelta:
				if ev.Delta != "" {
					streamed = true
					d.host.Emit(&wire.TextDelta{Turn: p.Turn, Text: ev.Delta})
				}
			case dsml.EventReasoningDelta:
				if ev.Delta != "" {
					d.host.Emit(&wire.ThoughtDelta{Turn: p.Turn, Text: ev.Delta})
				}
			}
			// Tool-call events are not forwarded: the gate reports each
			// call when it actually runs.
		},
	})
	if ctx.Err() != nil {
		// A cancelled turn leaves the conversation as it was before it.
		return &wire.TurnComplete{Status: wire.StatusCancelled, Denied: gate.Denied()}
	}
	if err != nil {
		msg := err.Error()
		if errors.Is(err, ds4go.ErrContextFull) {
			msg = "the conversation no longer fits in the model's context; start a new session"
		}
		return &wire.TurnComplete{Status: wire.StatusError, ErrorKind: wire.ErrModel, Error: msg, Denied: gate.Denied()}
	}

	// Text reaches the host exactly once. Without live stream events (the
	// case when generation is replaced by a function) nothing was sent as
	// it was produced, so send what each assistant turn said now.
	// ds4go trims each assistant turn, so turns are set apart by a blank line.
	if !streamed {
		sep := ""
		for _, m := range result.History[len(d.history)+1:] {
			if m.Role == "assistant" && strings.TrimSpace(m.Content) != "" {
				d.host.Emit(&wire.TextDelta{Turn: p.Turn, Text: sep + m.Content})
				sep = "\n\n"
			}
		}
	}
	d.history = result.History
	return &wire.TurnComplete{Status: wire.StatusSuccess, Text: result.Assistant.Content, Denied: gate.Denied()}
}

// Close ends the driver's session on the engine. The engine stays open: it
// belongs to the application.
func (d *Driver) Close() error {
	if d.session != nil {
		d.session.Close()
		d.session = nil
	}
	return nil
}

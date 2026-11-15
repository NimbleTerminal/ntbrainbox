// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"nimbleterminal.dev/ntbrainbox/wire"
)

// ToolHandler runs a host-bridged tool. args is the arguments object,
// already validated against the tool's input schema ("{}" when it takes
// none). The result is marshaled to JSON for the model. A returned error is
// shown to the model as a failed call, so its message should say what went
// wrong in terms the model can act on.
//
// Handlers run on the session's goroutines, concurrently with each other.
type ToolHandler func(ctx context.Context, args json.RawMessage) (any, error)

type hostTool struct {
	spec    wire.ToolSpec
	handler ToolHandler
	schema  *jsonschema.Resolved
}

// HostTools is the registry of host-bridged tools: tools that run in the
// host process because they need host state or credentials that must never
// enter the worker. It is safe for concurrent use. A session snapshots the
// registry's specs when it starts; tools registered later are callable but
// not announced to that session's agent.
type HostTools struct {
	mu    sync.RWMutex
	tools map[string]*hostTool
}

// NewHostTools returns an empty registry.
func NewHostTools() *HostTools { return &HostTools{tools: make(map[string]*hostTool)} }

// MaxToolNameLen is the longest tool name a registry accepts. It leaves
// room for the prefixes harnesses add to a tool's name.
const MaxToolNameLen = 48

var toolNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)?$`)

// Register adds a tool. The name is lower-case letters, digits and
// underscores, optionally in two parts joined by a dot ("chart.zoom"), at
// most [MaxToolNameLen] bytes. A description is required: it is all the
// model knows about the tool. A tool is treated as changing something, and
// so needing approval on every call, unless spec.ReadOnly is set.
func (t *HostTools) Register(spec wire.ToolSpec, h ToolHandler) error {
	if len(spec.Name) > MaxToolNameLen || !toolNameRE.MatchString(spec.Name) {
		return fmt.Errorf("ntbrainbox: %q is not a valid tool name", spec.Name)
	}
	if strings.TrimSpace(spec.Description) == "" {
		return fmt.Errorf("ntbrainbox: tool %q needs a description", spec.Name)
	}
	if h == nil {
		return fmt.Errorf("ntbrainbox: tool %q has no handler", spec.Name)
	}
	ht := &hostTool{spec: spec, handler: h}
	if len(spec.InputSchema) > 0 {
		var s jsonschema.Schema
		if err := json.Unmarshal(spec.InputSchema, &s); err != nil {
			return fmt.Errorf("ntbrainbox: tool %q: input schema: %w", spec.Name, err)
		}
		if s.Type != "object" {
			return fmt.Errorf("ntbrainbox: tool %q: input schema must have \"type\": \"object\"", spec.Name)
		}
		rs, err := s.Resolve(nil)
		if err != nil {
			return fmt.Errorf("ntbrainbox: tool %q: input schema: %w", spec.Name, err)
		}
		ht.schema = rs
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dup := t.tools[spec.Name]; dup {
		return fmt.Errorf("ntbrainbox: tool %q is already registered", spec.Name)
	}
	t.tools[spec.Name] = ht
	return nil
}

// RegisterFunc adds a tool whose arguments are a Go struct. The input
// schema is inferred from In's fields and their json and jsonschema tags.
func RegisterFunc[In any](t *HostTools, spec wire.ToolSpec, fn func(ctx context.Context, in In) (any, error)) error {
	s, err := jsonschema.For[In](nil)
	if err != nil {
		return fmt.Errorf("ntbrainbox: tool %q: cannot infer a schema from %T: %w", spec.Name, *new(In), err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("ntbrainbox: tool %q: %w", spec.Name, err)
	}
	spec.InputSchema = raw
	return t.Register(spec, func(ctx context.Context, args json.RawMessage) (any, error) {
		var in In
		if err := json.Unmarshal(args, &in); err != nil {
			return nil, fmt.Errorf("invalid arguments: %w", err)
		}
		return fn(ctx, in)
	})
}

// Specs returns the registered tools' descriptions, sorted by name.
func (t *HostTools) Specs() []wire.ToolSpec {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make([]wire.ToolSpec, 0, len(t.tools))
	for _, ht := range t.tools {
		out = append(out, ht.spec)
	}
	slices.SortFunc(out, func(a, b wire.ToolSpec) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Lookup returns the description of a registered tool.
func (t *HostTools) Lookup(name string) (wire.ToolSpec, bool) {
	if t == nil {
		return wire.ToolSpec{}, false
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	ht, ok := t.tools[name]
	if !ok {
		return wire.ToolSpec{}, false
	}
	return ht.spec, true
}

// errToolCall marks an error whose message is safe and useful to show the model.
var errToolCall = errors.New("tool call failed")

// Call runs a tool: it checks the arguments against the tool's schema, runs
// the handler, and marshals the result. A handler panic is returned as an
// error, not propagated.
func (t *HostTools) Call(ctx context.Context, name string, args json.RawMessage) (result json.RawMessage, err error) {
	var ht *hostTool
	if t != nil {
		t.mu.RLock()
		ht = t.tools[name]
		t.mu.RUnlock()
	}
	if ht == nil {
		return nil, fmt.Errorf("%w: no tool named %q", errToolCall, name)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return nil, fmt.Errorf("%w: arguments are not JSON: %v", errToolCall, err)
	}
	if _, isObject := v.(map[string]any); !isObject {
		return nil, fmt.Errorf("%w: arguments must be a JSON object", errToolCall)
	}
	if ht.schema != nil {
		if err := ht.schema.Validate(v); err != nil {
			return nil, fmt.Errorf("%w: invalid arguments: %v", errToolCall, err)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			result, err = nil, fmt.Errorf("%w: tool %q panicked: %v", errToolCall, name, r)
		}
	}()
	out, err := ht.handler(ctx, args)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("%w: tool %q returned a value that is not JSON: %v", errToolCall, name, err)
	}
	return b, nil
}

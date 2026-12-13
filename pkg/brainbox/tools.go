// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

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

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// Image is encoded image data a host tool returns, such as a PNG. See
// [ToolHandler].
type Image = wire.Image

// Content is one block of a host tool's result: text, an image, or both
// (text first). See [ToolHandler].
type Content = wire.Content

// ToolHandler runs a host-bridged tool. args is the arguments object,
// already validated against the tool's input schema ("{}" when it takes
// none). A returned error is shown to the model as a failed call, so its
// message should say what went wrong in terms the model can act on.
//
// The result reaches the model in one of two forms. An [Image], a *Image,
// a [Content] or a []Content is returned as text and image blocks, for a
// harness that can show images to the model; a harness that cannot gets the
// text, and for each image a placeholder such as
// "[image omitted: image/png, 2048 bytes]". An image needs a media type
// beginning "image/" and some data. Any other value is marshaled to JSON,
// and a string reaches the model as that text.
//
// Handlers run on the session's goroutines, concurrently with each other.
type ToolHandler func(ctx context.Context, args json.RawMessage) (any, error)

// CallInfo identifies a host tool invocation within a session or grant.
type CallInfo struct {
	// ToolCall is the model's call id, matching [wire.ApprovalRequest.ToolCall]
	// when the worker supplied one.
	ToolCall string
	// Turn is the turn the call belongs to, when run inside a session.
	Turn string
}

type callInfoKey struct{}

// WithCall attaches call metadata to ctx for a [ToolHandler].
func WithCall(ctx context.Context, info CallInfo) context.Context {
	return context.WithValue(ctx, callInfoKey{}, info)
}

// CallFrom returns the call metadata attached to ctx, if any.
func CallFrom(ctx context.Context) (CallInfo, bool) {
	info, ok := ctx.Value(callInfoKey{}).(CallInfo)
	return info, ok && (info.ToolCall != "" || info.Turn != "")
}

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
// so needing approval on every call, unless spec.ReadOnly is set. A session
// enforces that: see [Session.Decide].
func (t *HostTools) Register(spec wire.ToolSpec, h ToolHandler) error {
	if len(spec.Name) > MaxToolNameLen || !toolNameRE.MatchString(spec.Name) {
		return fmt.Errorf("brainbox: %q is not a valid tool name", spec.Name)
	}
	if strings.TrimSpace(spec.Description) == "" {
		return fmt.Errorf("brainbox: tool %q needs a description", spec.Name)
	}
	if h == nil {
		return fmt.Errorf("brainbox: tool %q has no handler", spec.Name)
	}
	ht := &hostTool{spec: spec, handler: h}
	if len(spec.InputSchema) > 0 {
		var s jsonschema.Schema
		if err := json.Unmarshal(spec.InputSchema, &s); err != nil {
			return fmt.Errorf("brainbox: tool %q: input schema: %w", spec.Name, err)
		}
		if s.Type != "object" {
			return fmt.Errorf("brainbox: tool %q: input schema must have \"type\": \"object\"", spec.Name)
		}
		rs, err := s.Resolve(nil)
		if err != nil {
			return fmt.Errorf("brainbox: tool %q: input schema: %w", spec.Name, err)
		}
		ht.schema = rs
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, dup := t.tools[spec.Name]; dup {
		return fmt.Errorf("brainbox: tool %q is already registered", spec.Name)
	}
	t.tools[spec.Name] = ht
	return nil
}

// RegisterFunc adds a tool whose arguments are a Go struct. The input
// schema is inferred from In's fields and their json and jsonschema tags.
func RegisterFunc[In any](t *HostTools, spec wire.ToolSpec, fn func(ctx context.Context, in In) (any, error)) error {
	s, err := jsonschema.For[In](nil)
	if err != nil {
		return fmt.Errorf("brainbox: tool %q: cannot infer a schema from %T: %w", spec.Name, *new(In), err)
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("brainbox: tool %q: %w", spec.Name, err)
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

// ToolResult is what a host tool returned. Exactly one of JSON and Content
// is set: JSON for an ordinary result, Content for text and images.
type ToolResult struct {
	JSON    json.RawMessage
	Content []wire.Content
}

// Call runs a tool: it checks the arguments against the tool's schema, runs
// the handler, and marshals the result. A handler panic is returned as an
// error, not propagated. A tool that returned content, not a JSON value,
// comes back as its text with a placeholder for each image, as a JSON
// string; use [HostTools.CallContent] to get the images.
func (t *HostTools) Call(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	r, err := t.CallContent(ctx, name, args)
	if err != nil {
		return nil, err
	}
	if r.Content != nil {
		return json.Marshal(wire.ContentText(r.Content))
	}
	return r.JSON, nil
}

// CallContent is [HostTools.Call] without flattening: a tool that returned
// text and images gets them back as [ToolResult.Content].
func (t *HostTools) CallContent(ctx context.Context, name string, args json.RawMessage) (result ToolResult, err error) {
	var ht *hostTool
	if t != nil {
		t.mu.RLock()
		ht = t.tools[name]
		t.mu.RUnlock()
	}
	if ht == nil {
		return ToolResult{}, fmt.Errorf("%w: no tool named %q", errToolCall, name)
	}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	var v any
	if err := json.Unmarshal(args, &v); err != nil {
		return ToolResult{}, fmt.Errorf("%w: arguments are not JSON: %v", errToolCall, err)
	}
	if _, isObject := v.(map[string]any); !isObject {
		return ToolResult{}, fmt.Errorf("%w: arguments must be a JSON object", errToolCall)
	}
	if ht.schema != nil {
		if err := ht.schema.Validate(v); err != nil {
			return ToolResult{}, fmt.Errorf("%w: invalid arguments: %v", errToolCall, err)
		}
	}
	defer func() {
		if r := recover(); r != nil {
			result, err = ToolResult{}, fmt.Errorf("%w: tool %q panicked: %v", errToolCall, name, r)
		}
	}()
	out, err := ht.handler(ctx, args)
	if err != nil {
		return ToolResult{}, err
	}
	content, isContent, err := asContent(out)
	if err != nil {
		return ToolResult{}, fmt.Errorf("%w: tool %q: %v", errToolCall, name, err)
	}
	if isContent {
		return ToolResult{Content: content}, nil
	}
	b, err := json.Marshal(out)
	if err != nil {
		return ToolResult{}, fmt.Errorf("%w: tool %q returned a value that is not JSON: %v", errToolCall, name, err)
	}
	return ToolResult{JSON: b}, nil
}

// asContent recognizes a handler result that is content, and checks it.
func asContent(out any) (content []wire.Content, ok bool, err error) {
	switch v := out.(type) {
	case wire.Image:
		content = []wire.Content{{Image: &v}}
	case *wire.Image:
		if v == nil {
			return nil, true, errors.New("returned a nil image")
		}
		content = []wire.Content{{Image: v}}
	case wire.Content:
		content = []wire.Content{v}
	case []wire.Content:
		if len(v) == 0 {
			return nil, true, errors.New("returned no content")
		}
		content = v
	default:
		return nil, false, nil
	}
	for i, c := range content {
		if c.Text == "" && c.Image == nil {
			return nil, true, fmt.Errorf("content block %d is empty", i)
		}
		if c.Image != nil && (!strings.HasPrefix(c.Image.MediaType, "image/") || len(c.Image.Data) == 0) {
			return nil, true, fmt.Errorf("content block %d is not an image: it needs a media type beginning \"image/\" and data", i)
		}
	}
	return content, true, nil
}

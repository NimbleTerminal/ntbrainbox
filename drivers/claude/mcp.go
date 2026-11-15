// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package claude

import (
	"context"
	"encoding/json"
	"errors"

	"nimbleterminal.dev/ntbrainbox/worker"
)

// The CLI reaches host tools by speaking MCP to a server of type "sdk": each
// JSON-RPC message arrives as a control request and is answered with a
// control response. Only the handful of methods the CLI uses are served.

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpTool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations,omitempty"`
}

type mcpContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpCallResult struct {
	Content []mcpContent `json:"content"`
	IsError bool         `json:"isError,omitempty"`
}

const (
	rpcMethodNotFound = -32601
	rpcInvalidParams  = -32602
)

// callFunc runs a host tool by its host name.
type callFunc func(ctx context.Context, hostName string, args json.RawMessage) (json.RawMessage, error)

// serveMCP answers one JSON-RPC message addressed to a tool server. It
// returns nil for a notification, which has no reply.
func serveMCP(ctx context.Context, tools *toolTable, server string, msg json.RawMessage, call callFunc) json.RawMessage {
	var req rpcRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return nil
	}
	if len(req.ID) == 0 || string(req.ID) == "null" {
		return nil // a notification
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: req.ID}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if p.ProtocolVersion == "" {
			p.ProtocolVersion = "2025-06-18"
		}
		resp.Result = map[string]any{
			"protocolVersion": p.ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": server, "version": "1"},
		}

	case "ping":
		resp.Result = map[string]any{}

	case "tools/list":
		list := []mcpTool{}
		for _, n := range tools.servers[server] {
			spec := tools.specs[n.host]
			t := mcpTool{Name: n.tool, Title: spec.Title, Description: spec.Description, InputSchema: spec.InputSchema}
			if len(t.InputSchema) == 0 {
				t.InputSchema = json.RawMessage(`{"type":"object"}`)
			}
			if spec.ReadOnly {
				t.Annotations = map[string]any{"readOnlyHint": true}
			}
			list = append(list, t)
		}
		resp.Result = map[string]any{"tools": list}

	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			resp.Error = &rpcError{Code: rpcInvalidParams, Message: "invalid params"}
			break
		}
		n, ok := tools.byCLI[toolName{server: server, tool: p.Name}.cli()]
		if !ok {
			resp.Error = &rpcError{Code: rpcInvalidParams, Message: "unknown tool: " + p.Name}
			break
		}
		result, err := call(ctx, n.host, p.Arguments)
		resp.Result = toCallResult(result, err)

	default:
		resp.Error = &rpcError{Code: rpcMethodNotFound, Message: "method not found: " + req.Method}
	}
	b, err := json.Marshal(resp)
	if err != nil {
		b, _ = json.Marshal(rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32603, Message: "internal error"}})
	}
	return b
}

// toCallResult turns a host tool's outcome into what the model reads: a
// string result as that text, any other JSON as its JSON text, and a failure
// as an error result carrying the message.
func toCallResult(result json.RawMessage, err error) mcpCallResult {
	if err != nil {
		msg := err.Error()
		var te *worker.ToolError
		if errors.As(err, &te) {
			msg = te.Message
		}
		return mcpCallResult{Content: []mcpContent{{Type: "text", Text: msg}}, IsError: true}
	}
	text := string(result)
	var s string
	if json.Unmarshal(result, &s) == nil {
		text = s
	}
	return mcpCallResult{Content: []mcpContent{{Type: "text", Text: text}}}
}

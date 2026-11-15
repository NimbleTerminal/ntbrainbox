// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package proto

import (
	"bytes"
	"encoding/json"
)

// Wire "type" values written by the CLI.
const (
	TypeSystem          = "system"
	TypeStreamEvent     = "stream_event"
	TypeAssistant       = "assistant"
	TypeUser            = "user"
	TypeResult          = "result"
	TypeRateLimit       = "rate_limit_event"
	TypeControlRequest  = "control_request"
	TypeControlResponse = "control_response"
	TypeControlCancel   = "control_cancel_request"
)

// Subtypes this package gives meaning to.
const (
	SubtypeInit           = "init"
	SubtypeStatus         = "status"
	SubtypeThinkingTokens = "thinking_tokens"
	SubtypeCanUseTool     = "can_use_tool"
	SubtypeMCPMessage     = "mcp_message"
	SubtypeInterrupt      = "interrupt"
	SubtypeSuccess        = "success"
	SubtypeError          = "error"
)

// Message is one line of CLI output. The concrete types are [*SystemInit],
// [*SystemStatus], [*SystemOther], [*StreamEvent], [*Assistant], [*User],
// [*Result], [*RateLimit], [*ControlRequest], [*ControlResponse],
// [*ControlCancel] and [*Unknown].
type Message interface {
	// RawJSON returns the line exactly as the CLI wrote it, without the
	// trailing newline. For a malformed line it is not valid JSON.
	RawJSON() json.RawMessage
	wire()
}

type base struct{ raw json.RawMessage }

func (b *base) RawJSON() json.RawMessage { return b.raw }
func (b *base) wire()                    {}

// Header holds the fields nearly every line carries.
type Header struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	UUID      string `json:"uuid,omitempty"`
}

// MCPServerStatus is one entry of system/init's mcp_servers list.
type MCPServerStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "connected", "failed", ...
}

// SystemInit is written at the start of every turn, not once per process.
type SystemInit struct {
	base
	Header
	CWD            string            `json:"cwd"`
	Model          string            `json:"model"`
	Tools          []string          `json:"tools"`
	MCPServers     []MCPServerStatus `json:"mcp_servers"`
	PermissionMode string            `json:"permissionMode"`
	Version        string            `json:"claude_code_version"`
	Capabilities   []string          `json:"capabilities"`
}

// SystemStatus reports what the CLI is doing, e.g. Status "requesting".
type SystemStatus struct {
	base
	Header
	Status string `json:"status"`
}

// SystemOther is any other system line: thinking_tokens, hook_started,
// hook_response, and subtypes added by later CLI versions.
type SystemOther struct {
	base
	Header
	// EstimatedTokens is set for subtype thinking_tokens.
	EstimatedTokens int `json:"estimated_tokens,omitempty"`
}

// StreamEvent wraps one raw Messages API streaming event. The CLI only writes
// these when started with --include-partial-messages.
type StreamEvent struct {
	base
	Header
	Event           StreamPayload `json:"event"`
	ParentToolUseID string        `json:"parent_tool_use_id"`
	APIMessageID    string        `json:"api_message_id"`
}

// StreamPayload is the Messages API event inside a [StreamEvent].
type StreamPayload struct {
	Type         string        `json:"type"` // message_start, content_block_delta, ...
	Index        int           `json:"index"`
	Delta        *StreamDelta  `json:"delta,omitempty"`
	ContentBlock *ContentBlock `json:"content_block,omitempty"`
}

// StreamDelta is the delta of a content_block_delta or message_delta event.
type StreamDelta struct {
	Type        string `json:"type"` // text_delta, thinking_delta, input_json_delta, signature_delta
	Text        string `json:"text,omitempty"`
	Thinking    string `json:"thinking,omitempty"`
	PartialJSON string `json:"partial_json,omitempty"`
	StopReason  string `json:"stop_reason,omitempty"`
}

// ContentBlock is one block of an assistant or user message. Which fields are
// set depends on Type: "text", "thinking", "tool_use" or "tool_result".
type ContentBlock struct {
	Type string `json:"type"`

	Text     string `json:"text,omitempty"`     // text
	Thinking string `json:"thinking,omitempty"` // thinking

	ID    string          `json:"id,omitempty"`    // tool_use
	Name  string          `json:"name,omitempty"`  // tool_use
	Input json.RawMessage `json:"input,omitempty"` // tool_use

	ToolUseID string            `json:"tool_use_id,omitempty"` // tool_result
	Content   ToolResultContent `json:"content,omitzero"`      // tool_result
	IsError   bool              `json:"is_error,omitempty"`    // tool_result
}

// ToolResultContent is a tool result's content, which the CLI writes either
// as a plain string or as a list of content blocks.
type ToolResultContent struct {
	// Text is the string form, or the text blocks of the list form joined
	// with newlines.
	Text string
	// Raw is the content exactly as written.
	Raw json.RawMessage
}

// UnmarshalJSON accepts a string, a list of blocks, or anything else (kept in Raw).
func (c *ToolResultContent) UnmarshalJSON(b []byte) error {
	c.Raw = append(c.Raw[:0], b...)
	c.Text = ""
	var s string
	if json.Unmarshal(b, &s) == nil {
		c.Text = s
		return nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(b, &blocks) == nil {
		var buf bytes.Buffer
		for _, blk := range blocks {
			if blk.Type != "text" {
				continue
			}
			if buf.Len() > 0 {
				buf.WriteByte('\n')
			}
			buf.WriteString(blk.Text)
		}
		c.Text = buf.String()
	}
	return nil
}

// MarshalJSON writes the content back in the form it was read.
func (c ToolResultContent) MarshalJSON() ([]byte, error) {
	if len(c.Raw) > 0 {
		return c.Raw, nil
	}
	return json.Marshal(c.Text)
}

// IsZero reports whether the content is absent.
func (c ToolResultContent) IsZero() bool { return len(c.Raw) == 0 && c.Text == "" }

// Blocks is a message's content. The CLI accepts and writes it either as a
// plain string or as a list of blocks; a string decodes to one text block.
type Blocks []ContentBlock

// UnmarshalJSON accepts a string or a list of blocks.
func (bs *Blocks) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*bs = Blocks{{Type: "text", Text: s}}
		return nil
	}
	var list []ContentBlock
	if err := json.Unmarshal(b, &list); err != nil {
		return err
	}
	*bs = list
	return nil
}

// Usage is token accounting as reported by the API.
type Usage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

// APIMessage is the Messages API message inside an [Assistant] line.
type APIMessage struct {
	ID         string `json:"id"`
	Model      string `json:"model"`
	Role       string `json:"role"`
	Content    Blocks `json:"content"`
	StopReason string `json:"stop_reason"`
	Usage      *Usage `json:"usage,omitempty"`
}

// Assistant is a completed piece of an assistant message. One API message can
// arrive as several Assistant lines that share Message.ID.
type Assistant struct {
	base
	Header
	Message         APIMessage `json:"message"`
	ParentToolUseID string     `json:"parent_tool_use_id"`
}

// User is a user-role message written by the CLI: tool results, the
// "[Request interrupted by user]" marker, or (IsReplay) an echo of input.
type User struct {
	base
	Header
	Message struct {
		Role    string `json:"role"`
		Content Blocks `json:"content"`
	} `json:"message"`
	ParentToolUseID string `json:"parent_tool_use_id"`
	IsReplay        bool   `json:"isReplay,omitempty"`
}

// PermissionDenial is one tool call the turn was not allowed to make.
type PermissionDenial struct {
	ToolName  string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id"`
	ToolInput json.RawMessage `json:"tool_input"`
}

// Result ends every turn. Subtype "success" does not mean the turn worked:
// check IsError and TerminalReason.
type Result struct {
	base
	Header
	IsError           bool               `json:"is_error"`
	Result            string             `json:"result"`
	NumTurns          int                `json:"num_turns"`
	DurationMS        int64              `json:"duration_ms"`
	DurationAPIMS     int64              `json:"duration_api_ms"`
	TotalCostUSD      float64            `json:"total_cost_usd"`
	Usage             Usage              `json:"usage"`
	PermissionDenials []PermissionDenial `json:"permission_denials"`
	TerminalReason    string             `json:"terminal_reason"` // completed, aborted_streaming, api_error, ...
	StopReason        string             `json:"stop_reason"`
	Errors            []string           `json:"errors"`
}

// RateLimit carries the account's rate-limit state after a request.
type RateLimit struct {
	base
	Header
	Info json.RawMessage `json:"rate_limit_info"`
}

// ControlRequest is the CLI asking the host something, and it waits for a
// [ControlResponse] with the same RequestID. Subtypes this package gives
// fields to: can_use_tool (a permission prompt, sent when the CLI was started
// with --permission-prompt-tool stdio) and mcp_message (a JSON-RPC message
// for an MCP server of type "sdk", which the host serves in-process).
type ControlRequest struct {
	base
	Type      string             `json:"type"`
	RequestID string             `json:"request_id"`
	Request   ControlRequestBody `json:"request"`
}

// ControlRequestBody is the payload of a [ControlRequest].
type ControlRequestBody struct {
	Subtype string `json:"subtype"`

	// The remaining fields are set for subtype can_use_tool.
	ToolName    string          `json:"tool_name,omitempty"`
	DisplayName string          `json:"display_name,omitempty"`
	Input       json.RawMessage `json:"input,omitempty"`
	ToolUseID   string          `json:"tool_use_id,omitempty"`
	MCPServer   *struct {
		Name string `json:"name"`
	} `json:"mcp_server,omitempty"`
	Title                 string          `json:"title,omitempty"`
	Description           string          `json:"description,omitempty"`
	DecisionReason        string          `json:"decision_reason,omitempty"`
	BlockedPath           string          `json:"blocked_path,omitempty"`
	PermissionSuggestions json.RawMessage `json:"permission_suggestions,omitempty"`

	// The remaining fields are set for subtype mcp_message.
	ServerName string          `json:"server_name,omitempty"`
	Message    json.RawMessage `json:"message,omitempty"`
}

// ControlResponse is the CLI's reply to a control request the host sent.
type ControlResponse struct {
	base
	Type     string `json:"type"`
	Response struct {
		Subtype   string          `json:"subtype"` // success or error
		RequestID string          `json:"request_id"`
		Response  json.RawMessage `json:"response,omitempty"`
		Error     string          `json:"error,omitempty"`
	} `json:"response"`
}

// ControlCancel is the CLI withdrawing a [ControlRequest] it sent earlier,
// for example a permission prompt made moot by an interrupt. The host stops
// working on the request and sends no response.
type ControlCancel struct {
	base
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
}

// Unknown is a line this package could not interpret: a type it has never
// seen, a known type whose shape changed, or bytes that are not JSON at all.
// Nothing is dropped; the line is in RawJSON.
type Unknown struct {
	base
	// Type is the line's "type" field when it could be read.
	Type string
	// Err says why the line was not interpreted. It is nil for a well-formed
	// line of an unrecognized type.
	Err error
}

// Parse interprets one line of CLI output. It never fails and never panics:
// anything it cannot interpret comes back as [*Unknown]. The line is copied.
func Parse(line []byte) Message {
	raw := json.RawMessage(bytes.Clone(bytes.TrimRight(line, "\r\n")))
	var h Header
	if err := json.Unmarshal(raw, &h); err != nil {
		return &Unknown{base: base{raw}, Err: err}
	}
	var m interface {
		Message
		setRaw(json.RawMessage)
	}
	switch h.Type {
	case TypeSystem:
		switch h.Subtype {
		case SubtypeInit:
			m = &SystemInit{}
		case SubtypeStatus:
			m = &SystemStatus{}
		default:
			m = &SystemOther{}
		}
	case TypeStreamEvent:
		m = &StreamEvent{}
	case TypeAssistant:
		m = &Assistant{}
	case TypeUser:
		m = &User{}
	case TypeResult:
		m = &Result{}
	case TypeRateLimit:
		m = &RateLimit{}
	case TypeControlRequest:
		m = &ControlRequest{}
	case TypeControlResponse:
		m = &ControlResponse{}
	case TypeControlCancel:
		m = &ControlCancel{}
	default:
		return &Unknown{base: base{raw}, Type: h.Type}
	}
	if err := json.Unmarshal(raw, m); err != nil {
		return &Unknown{base: base{raw}, Type: h.Type, Err: err}
	}
	m.setRaw(raw)
	return m
}

func (b *base) setRaw(raw json.RawMessage) { b.raw = raw }

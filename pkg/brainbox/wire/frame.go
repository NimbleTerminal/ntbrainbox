// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Package wire defines the protocol a host and an agent worker speak: a
// stream of frames, one JSON object per line, in both directions. In a
// confined session the stream is file descriptor 3, which leaves stdin,
// stdout and stderr free for the harness's own output. In an unconfined
// session it is an in-process pipe. The frames are the same either way.
//
// The protocol is harness-agnostic. A driver on the worker side adapts one
// agent harness to these frames; nothing here names a harness.
//
// Property names are lower-case and writers must spell them exactly. (This
// Go reader happens to match names without regard to case, as encoding/json
// does; other implementations need not, so do not rely on it.)
//
// Compatibility rules: a reader ignores properties it does not know and
// receives a frame of an unknown type as [*Unknown] instead of failing, and
// a frame may only gain optional properties. Anything else is a new
// [ProtocolVersion].
package wire

import (
	"encoding/json"
	"fmt"
	"strings"
)

// ProtocolVersion is sent in [Init] and [Ready]. The host refuses a worker
// that answers with a different one.
const ProtocolVersion = 1

// Frame is one protocol message. The concrete types are the structs in this
// file, always handled as pointers, plus [*Unknown].
type Frame interface {
	// FrameType is the value of the frame's "type" property.
	FrameType() string
}

// Frame types, host to worker.
const (
	TypeInit             = "init"
	TypePrompt           = "prompt"
	TypeCancel           = "cancel"
	TypeHostToolResponse = "host_tool_response"
	TypeApprovalDecision = "approval_decision"
	TypeClose            = "close"
)

// Frame types, worker to host.
const (
	TypeReady           = "ready"
	TypeStatus          = "status"
	TypeThoughtDelta    = "thought_delta"
	TypeTextDelta       = "text_delta"
	TypeTool            = "tool"
	TypeHostToolRequest = "host_tool_request"
	TypeApprovalRequest = "approval_request"
	TypeApprovalCancel  = "approval_cancel"
	TypeTurnComplete    = "turn_complete"
	TypeError           = "error"
)

// Topology says where the harness and its tools run.
type Topology string

// Topologies.
const (
	// TopologyDirect: no sandbox. The harness runs with the user's own
	// rights, so what it may touch is decided by which tools it is given.
	TopologyDirect Topology = "direct"
	// TopologyFullBox: the harness and its tools all run inside the sandbox.
	TopologyFullBox Topology = "full_box"
	// TopologySplitBox: the reasoning loop runs on the host and only the
	// tool runner is inside the sandbox, with no network.
	TopologySplitBox Topology = "split_box"
)

// ToolSpec describes a host-bridged tool: one that runs in the host process,
// because it needs host state or credentials that must never enter the
// worker.
type ToolSpec struct {
	// Name identifies the tool to the host: lower-case letters, digits,
	// underscores and dots, e.g. "chart.zoom". What the model sees is up to
	// the driver.
	Name string `json:"name"`
	// Title is a short human-readable name for dialogs and tool rows.
	Title string `json:"title,omitempty"`
	// Description tells the model what the tool does and when to use it.
	Description string `json:"description"`
	// InputSchema is a JSON Schema for the arguments object. Absent means
	// the tool takes no arguments.
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
	// ReadOnly marks a tool that changes nothing. Read-only tools run
	// without approval; every other host tool needs approval per call.
	ReadOnly bool `json:"read_only,omitempty"`
}

// Access names a kind of thing a harness can do with its own tools, apart
// from the host-bridged tools. The categories are the same for every
// harness; each driver maps them onto whatever tools its harness has. A
// harness is given none of them unless the host grants it.
type Access string

// Access categories.
const (
	AccessReadFiles   Access = "read_files"   // read and search files in the workspace
	AccessWriteFiles  Access = "write_files"  // create and edit files in the workspace
	AccessRunCommands Access = "run_commands" // run shell commands
	AccessFetch       Access = "fetch"        // fetch a URL the agent chooses
	AccessWebSearch   Access = "web_search"   // search the web
	AccessSubagents   Access = "subagents"    // start further agents of its own
)

// AllAccess lists every access category.
var AllAccess = []Access{AccessReadFiles, AccessWriteFiles, AccessRunCommands, AccessFetch, AccessWebSearch, AccessSubagents}

// MCPServer is an external MCP server the host grants the agent, beyond the
// host-bridged tools. Set Command for a server the worker starts and talks
// to over stdio, or URL for one it reaches over HTTP; not both. A server
// started by command runs wherever the worker runs, with the worker's rights.
type MCPServer struct {
	// Name identifies the server: lower-case letters, digits and underscores.
	Name    string            `json:"name"`
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// Init is the first frame the host sends. The worker answers with [Ready]
// or [Error].
type Init struct {
	Protocol int      `json:"protocol"`
	Topology Topology `json:"topology"`
	// Workspace is the directory the agent works in.
	Workspace string `json:"workspace,omitempty"`
	// Home and Tmp are per-session scratch directories the worker should
	// use as HOME and TMPDIR. Empty in a direct session, which uses the
	// user's own.
	Home string `json:"home,omitempty"`
	Tmp  string `json:"tmp,omitempty"`
	// Model names the model, in the harness's own vocabulary. Empty means
	// the harness's default.
	Model string `json:"model,omitempty"`
	// SystemPrompt is appended to the harness's own system prompt.
	SystemPrompt string `json:"system_prompt,omitempty"`
	// Resume, when set, continues the conversation with this id instead of
	// starting a new one. See [Ready.Session].
	Resume string `json:"resume,omitempty"`
	// Tools are the host-bridged tools the agent may call.
	Tools []ToolSpec `json:"tools,omitempty"`
	// Access grants the harness use of its own tools, by category. Absent
	// means none: the agent has only the host-bridged tools. A category the
	// harness has no tools for is simply not available; [Ready.Access] says
	// what was actually enabled.
	Access []Access `json:"access,omitempty"`
	// MCPServers grants external MCP servers. A worker that cannot provide
	// one of them must refuse to start rather than run without it.
	MCPServers []MCPServer `json:"mcp_servers,omitempty"`
	// MaxCostUSD, when positive, is the most this worker may spend. The
	// host enforces its own budget between turns; a driver whose harness
	// can stop mid-turn on cost should apply this too.
	MaxCostUSD float64 `json:"max_cost_usd,omitempty"`
	// Config carries driver-specific settings. A driver ignores keys it
	// does not know.
	Config map[string]string `json:"config,omitempty"`
}

// Attachment is non-text content sent with a prompt.
type Attachment struct {
	MediaType string `json:"media_type"`
	// Data is the content, base64-encoded by encoding/json.
	Data []byte `json:"data"`
	Name string `json:"name,omitempty"`
}

// Prompt starts a turn. The worker ends it with exactly one [TurnComplete]
// carrying the same Turn.
type Prompt struct {
	Turn        string       `json:"turn"`
	Text        string       `json:"text"`
	Attachments []Attachment `json:"attachments,omitempty"`
	// OutputSchema, when set, asks for a final answer matching this JSON
	// Schema, returned in [TurnComplete.Output].
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	// Tools, when present, narrows the host-bridged tools offered for this
	// turn to the named ones; an empty list offers none. Absent offers all
	// of them. It can only narrow: a name not in [Init.Tools] is ignored.
	// Needs [CapToolSelection].
	Tools *[]string `json:"tools,omitempty"`
}

// Cancel aborts a turn. The worker stops the turn, cleans up anything it
// started, and still sends the turn's [TurnComplete], with status cancelled.
type Cancel struct {
	Turn string `json:"turn"`
}

// HostToolResponse answers a [HostToolRequest]. At most one of Result,
// Content and Error is set. Result is the tool's JSON result. Content is
// the alternative for a tool that returns text and images; a reader that
// does not know the property sees an empty result.
type HostToolResponse struct {
	ID      string          `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Content []Content       `json:"content,omitempty"`
	Error   string          `json:"error,omitempty"`
}

// Content is one block of a tool result: text, an image, or both (text
// first). Data travels base64-encoded, as encoding/json does for bytes.
type Content struct {
	Text  string `json:"text,omitempty"`
	Image *Image `json:"image,omitempty"`
}

// Image is encoded image data, such as a PNG.
type Image struct {
	// MediaType is the MIME type, such as "image/png".
	MediaType string `json:"media_type"`
	Data      []byte `json:"data"`
}

// ContentText flattens content to text for a harness that cannot take
// images. Each image becomes "[image omitted: image/png, N bytes]". Blocks
// are joined with newlines.
func ContentText(content []Content) string {
	var parts []string
	for _, c := range content {
		if c.Text != "" {
			parts = append(parts, c.Text)
		}
		if c.Image != nil {
			parts = append(parts, fmt.Sprintf("[image omitted: %s, %d bytes]", c.Image.MediaType, len(c.Image.Data)))
		}
	}
	return strings.Join(parts, "\n")
}

// Decision is the answer to an approval request.
type Decision string

// Decisions.
const (
	DecisionAllowOnce    Decision = "allow_once"
	DecisionAllowSession Decision = "allow_session"
	DecisionDeny         Decision = "deny"
)

// DecisionBasis says who or what answered an [ApprovalRequest].
type DecisionBasis string

// Decision bases.
const (
	BasisHuman     DecisionBasis = "human"
	BasisTrust     DecisionBasis = "trust"
	BasisAllowList DecisionBasis = "allowlist"
	BasisPolicy    DecisionBasis = "policy"
)

// ApprovalDecision answers an [ApprovalRequest].
type ApprovalDecision struct {
	ID       string   `json:"id"`
	Decision Decision `json:"decision"`
	// Basis says who or what made the decision, for auditing and totals.
	Basis DecisionBasis `json:"basis,omitempty"`
	// Subject is the human-readable summary of what was decided, as shown
	// to a person or logged by policy.
	Subject string `json:"subject,omitempty"`
	// Args, when allowing, replaces the tool's arguments.
	Args json.RawMessage `json:"args,omitempty"`
	// Message, when denying, is shown to the model as the reason.
	Message string `json:"message,omitempty"`
}

// Close asks the worker to shut down cleanly. The host reaps the worker's
// process group afterwards whether or not it complies.
type Close struct{}

// Ready answers [Init]: the worker is up and can take prompts.
type Ready struct {
	Protocol int `json:"protocol"`
	// Harness and HarnessVersion identify what the driver launched.
	Harness        string `json:"harness"`
	HarnessVersion string `json:"harness_version,omitempty"`
	// Session is the harness's id for the conversation. Passing it as
	// [Init.Resume] to a later worker continues the conversation, if
	// Capabilities includes [CapResume].
	Session string `json:"session,omitempty"`
	Model   string `json:"model,omitempty"`
	// Capabilities lists optional features this worker supports.
	Capabilities []string `json:"capabilities,omitempty"`
	// Access lists the access categories the worker enabled: those the host
	// granted that the harness has tools for.
	Access []Access `json:"access,omitempty"`
}

// Capabilities a worker may list in [Ready].
const (
	CapResume           = "resume"            // Init.Resume continues a conversation
	CapThoughts         = "thoughts"          // sends ThoughtDelta frames
	CapStructuredOutput = "structured_output" // honors Prompt.OutputSchema
	CapAttachments      = "attachments"       // honors Prompt.Attachments
	CapUsage            = "usage"             // TurnComplete carries usage and cost
	CapToolSelection    = "tool_selection"    // honors Prompt.Tools
	CapMCPServers       = "mcp_servers"       // honors Init.MCPServers
)

// Status is a progress hint for a status line. It carries no content.
type Status struct {
	Turn string `json:"turn,omitempty"`
	// Phase is "requesting" while a model request is being sent and
	// "thinking" while the model reasons.
	Phase string `json:"phase"`
	// ThinkingTokens is a running estimate, when the harness has one.
	ThinkingTokens int `json:"thinking_tokens,omitempty"`
}

// Phases of [Status].
const (
	PhaseRequesting = "requesting"
	PhaseThinking   = "thinking"
)

// ThoughtDelta is a fragment of the model's reasoning as it streams.
type ThoughtDelta struct {
	Turn string `json:"turn"`
	Text string `json:"text"`
}

// TextDelta is a fragment of the assistant's reply. A turn's reply reaches
// the host exactly once as deltas; a harness that does not stream sends the
// whole reply as one delta.
type TextDelta struct {
	Turn string `json:"turn"`
	// Message groups the deltas of one assistant message.
	Message string `json:"message,omitempty"`
	Text    string `json:"text"`
}

// Phases of [Tool].
const (
	ToolStarted   = "started"
	ToolCompleted = "completed"
)

// Tool reports a tool call starting or finishing, so the host can show
// progress. It is a notification: the host does not answer it. Started and
// completed frames for one call share an ID and may be separated by other
// frames in any order.
type Tool struct {
	Turn string `json:"turn"`
	ID   string `json:"id"`
	// Name is the tool. For a host-bridged tool it is the [ToolSpec.Name]
	// and Host is true; otherwise it is the harness's name for one of its
	// own tools.
	Name  string `json:"name"`
	Host  bool   `json:"host,omitempty"`
	Phase string `json:"phase"`
	// Args is set on started.
	Args json.RawMessage `json:"args,omitempty"`
	// Result and IsError are set on completed. IsError is also true for a
	// call that was denied approval.
	Result  string `json:"result,omitempty"`
	IsError bool   `json:"is_error,omitempty"`
}

// HostToolRequest asks the host to run a host-bridged tool. The host
// answers with a [HostToolResponse] carrying the same ID.
type HostToolRequest struct {
	ID   string `json:"id"`
	Turn string `json:"turn,omitempty"`
	// ToolCall is the model's call id, matching [Tool.ID] and
	// [ApprovalRequest.ToolCall] when the worker has one.
	ToolCall string          `json:"tool_call,omitempty"`
	Name     string          `json:"name"`
	Args     json.RawMessage `json:"args,omitempty"`
}

// ApprovalRequest asks for a person's sign-off on a tool call. The turn
// waits until the host sends an [ApprovalDecision] with the same ID, or the
// worker withdraws the request with [ApprovalCancel].
type ApprovalRequest struct {
	ID   string `json:"id"`
	Turn string `json:"turn,omitempty"`
	// Tool and Host identify the tool as in [Tool]. ToolCall is the ID of
	// the matching Tool frames.
	Tool     string          `json:"tool"`
	Host     bool            `json:"host,omitempty"`
	ToolCall string          `json:"tool_call,omitempty"`
	Args     json.RawMessage `json:"args,omitempty"`
	// Title and Reason are the harness's wording for the prompt and for
	// why it is asking, when it has any.
	Title  string `json:"title,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ApprovalCancel withdraws an [ApprovalRequest] that no longer needs an
// answer, for example because its turn was cancelled.
type ApprovalCancel struct {
	ID string `json:"id"`
}

// Turn statuses.
const (
	StatusSuccess   = "success"
	StatusCancelled = "cancelled"
	StatusError     = "error"
)

// Usage is token accounting for a turn.
type Usage struct {
	InputTokens      int64 `json:"input_tokens,omitempty"`
	OutputTokens     int64 `json:"output_tokens,omitempty"`
	CacheReadTokens  int64 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int64 `json:"cache_write_tokens,omitempty"`
}

// TurnComplete ends a turn.
type TurnComplete struct {
	Turn   string `json:"turn"`
	Status string `json:"status"`
	// Text is the final assistant text of the turn.
	Text string `json:"text,omitempty"`
	// Output is the structured output, if the prompt asked for one.
	Output json.RawMessage `json:"output,omitempty"`
	// Error and ErrorKind describe a turn with status error.
	Error     string    `json:"error,omitempty"`
	ErrorKind ErrorKind `json:"error_kind,omitempty"`
	// Usage and CostUSD are present when the worker lists [CapUsage].
	Usage      *Usage  `json:"usage,omitempty"`
	CostUSD    float64 `json:"cost_usd,omitempty"`
	DurationMS int64   `json:"duration_ms,omitempty"`
	// Denied lists the IDs of tool calls that were refused approval.
	Denied []string `json:"denied,omitempty"`
}

// ErrorKind classifies an [Error] or a failed turn.
type ErrorKind string

// Error kinds.
const (
	ErrNotInstalled     ErrorKind = "not_installed"     // the harness is not on this machine
	ErrNotAuthenticated ErrorKind = "not_authenticated" // the user is not logged in to the harness
	ErrSessionNotFound  ErrorKind = "session_not_found" // Init.Resume names no known conversation
	ErrToolsUnavailable ErrorKind = "tools_unavailable" // host tools did not reach the harness
	ErrModel            ErrorKind = "model"             // the model request failed
	ErrProtocol         ErrorKind = "protocol"          // one side broke this protocol
	ErrInternal         ErrorKind = "internal"          // the driver or harness failed
	ErrBusy             ErrorKind = "busy"              // a prompt arrived while a turn was running
	ErrBudget           ErrorKind = "budget"            // a spending or turn limit was reached
	ErrUnsupported      ErrorKind = "unsupported"       // the worker cannot do what was asked
)

// Error reports a problem that is not the outcome of a turn. Sent in place
// of [Ready] it means the worker could not start. Fatal means the worker is
// about to exit.
type Error struct {
	Kind    ErrorKind `json:"kind"`
	Message string    `json:"message"`
	Fatal   bool      `json:"fatal,omitempty"`
}

// Unknown is a line that is not a frame this package knows: a type added by
// a later protocol version, a known type with a broken shape, or bytes that
// are not JSON. The line is kept in Raw.
type Unknown struct {
	// Type is the line's "type" property when it could be read.
	Type string
	Raw  json.RawMessage
	// Err says why the line was not understood. It is nil for a well-formed
	// frame of an unrecognized type.
	Err error
}

func (*Init) FrameType() string             { return TypeInit }
func (*Prompt) FrameType() string           { return TypePrompt }
func (*Cancel) FrameType() string           { return TypeCancel }
func (*HostToolResponse) FrameType() string { return TypeHostToolResponse }
func (*ApprovalDecision) FrameType() string { return TypeApprovalDecision }
func (*Close) FrameType() string            { return TypeClose }
func (*Ready) FrameType() string            { return TypeReady }
func (*Status) FrameType() string           { return TypeStatus }
func (*ThoughtDelta) FrameType() string     { return TypeThoughtDelta }
func (*TextDelta) FrameType() string        { return TypeTextDelta }
func (*Tool) FrameType() string             { return TypeTool }
func (*HostToolRequest) FrameType() string  { return TypeHostToolRequest }
func (*ApprovalRequest) FrameType() string  { return TypeApprovalRequest }
func (*ApprovalCancel) FrameType() string   { return TypeApprovalCancel }
func (*TurnComplete) FrameType() string     { return TypeTurnComplete }
func (*Error) FrameType() string            { return TypeError }
func (u *Unknown) FrameType() string        { return u.Type }

// newFrame returns an empty frame of the given type, or nil.
func newFrame(typ string) Frame {
	switch typ {
	case TypeInit:
		return &Init{}
	case TypePrompt:
		return &Prompt{}
	case TypeCancel:
		return &Cancel{}
	case TypeHostToolResponse:
		return &HostToolResponse{}
	case TypeApprovalDecision:
		return &ApprovalDecision{}
	case TypeClose:
		return &Close{}
	case TypeReady:
		return &Ready{}
	case TypeStatus:
		return &Status{}
	case TypeThoughtDelta:
		return &ThoughtDelta{}
	case TypeTextDelta:
		return &TextDelta{}
	case TypeTool:
		return &Tool{}
	case TypeHostToolRequest:
		return &HostToolRequest{}
	case TypeApprovalRequest:
		return &ApprovalRequest{}
	case TypeApprovalCancel:
		return &ApprovalCancel{}
	case TypeTurnComplete:
		return &TurnComplete{}
	case TypeError:
		return &Error{}
	}
	return nil
}

// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// AuditOptions configures an [AuditLog].
type AuditOptions struct {
	// Content also records what was said: prompt text, the assistant's
	// final text, and tool results. Without it the log holds what the agent
	// did (tools, arguments, approvals, outcomes, cost) and only the sizes
	// of what was said.
	Content bool
	// RedactArgs, when set, is given each tool call's arguments before they
	// are recorded, with the tool's name, and returns what to record in
	// their place: a host whose tools take secrets or licensed data removes
	// them here. Returning nil records no arguments. It is applied wherever
	// arguments appear: tool calls, host tool requests, approval requests,
	// and the changed arguments of an approval decision. The record's hash
	// covers what was recorded, not what was removed.
	//
	// It is called on the session's goroutines, possibly several at once,
	// and must not change args in place.
	RedactArgs func(tool string, args json.RawMessage) json.RawMessage
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
}

// AuditLog is an [Observer] that writes a session's activity as JSON lines:
// what the agent was given, what it was asked, every tool call with its
// arguments, every approval and decision, and how each turn ended and what
// it cost. Streaming deltas and status hints are not recorded.
//
// Each record carries a sequence number and the SHA-256 of the record before
// it, so a line removed, reordered or edited later is detectable with
// [VerifyAuditLog]. That is evidence of tampering, not protection from it:
// someone who can rewrite the whole file can recompute the chain, and the
// last record has nothing after it to vouch for it. To close both gaps, keep
// the value of [AuditLog.Head] somewhere the log's writer cannot reach and
// compare it with what VerifyAuditLog returns. Send the log itself somewhere
// the agent cannot write.
//
// Tool arguments are always recorded, because they are what the agent did.
// They can contain user data. Nothing is redacted unless
// [AuditOptions.RedactArgs] is set.
type AuditLog struct {
	opts AuditOptions

	mu   sync.Mutex
	w    io.Writer
	seq  int
	prev string // hex SHA-256 of the previous line
	err  error
	// asked is the tool each open approval request was about, by request
	// id, so a decision's changed arguments can be redacted by tool name.
	asked map[string]string
}

// NewAuditLog returns an audit log writing to w. Use one log per session, or
// share one among sessions if interleaved records are acceptable: the chain
// then covers the file, not each session.
func NewAuditLog(w io.Writer, opts AuditOptions) *AuditLog {
	return &AuditLog{w: w, opts: opts}
}

// Err returns the first error from writing the log. An audit log that
// cannot be written does not stop the session; check Err if it must.
func (a *AuditLog) Err() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.err
}

// Head returns the number of records written and the SHA-256 of the last
// one. Stored apart from the log, it pins the whole log's contents.
func (a *AuditLog) Head() (records int, hash string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.seq, a.prev
}

type auditRecord struct {
	Seq  int    `json:"seq"`
	Time string `json:"time"`
	Prev string `json:"prev"`
	// Dir is "to_worker", "from_worker" or "local".
	Dir  string         `json:"dir"`
	Type string         `json:"type"`
	Data map[string]any `json:"data,omitempty"`
}

func sized(m map[string]any, key, text string, include bool) {
	m[key+"_bytes"] = len(text)
	if include && text != "" {
		m[key] = text
	}
}

func raw(m map[string]any, key string, v json.RawMessage) {
	if len(v) > 0 && json.Valid(v) {
		m[key] = v
	}
}

// args records a tool call's arguments, after the host's redaction if any.
func (a *AuditLog) args(m map[string]any, key, tool string, v json.RawMessage) {
	if a.opts.RedactArgs != nil && len(v) > 0 {
		v = a.opts.RedactArgs(tool, v)
	}
	raw(m, key, v)
}

// approval remembers, or with forget returns and drops, the tool an approval
// request was about.
func (a *AuditLog) approval(id, tool string, forget bool) string {
	if a.opts.RedactArgs == nil {
		return ""
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if forget {
		tool = a.asked[id]
		delete(a.asked, id)
		return tool
	}
	if a.asked == nil {
		a.asked = map[string]string{}
	}
	a.asked[id] = tool
	return tool
}

// describe returns what to record for a frame, or nil to skip it.
func (a *AuditLog) describe(f wire.Frame) map[string]any {
	m := map[string]any{}
	switch f := f.(type) {
	case *wire.Status, *wire.ThoughtDelta, *wire.TextDelta:
		return nil

	case *wire.Init:
		m["topology"], m["workspace"], m["model"] = f.Topology, f.Workspace, f.Model
		m["system_prompt_bytes"] = len(f.SystemPrompt)
		if f.Resume != "" {
			m["resume"] = f.Resume
		}
		if f.MaxCostUSD > 0 {
			m["max_cost_usd"] = f.MaxCostUSD
		}
		tools := make([]map[string]any, 0, len(f.Tools))
		for _, t := range f.Tools {
			tools = append(tools, map[string]any{"name": t.Name, "read_only": t.ReadOnly})
		}
		m["tools"] = tools
		if len(f.Access) > 0 {
			m["access"] = f.Access
		}
		if len(f.MCPServers) > 0 {
			names := make([]string, 0, len(f.MCPServers))
			for _, srv := range f.MCPServers {
				names = append(names, srv.Name)
			}
			m["mcp_servers"] = names
		}
		if len(f.Config) > 0 {
			m["config"] = f.Config
		}
	case *wire.Ready:
		m["harness"], m["harness_version"], m["session"] = f.Harness, f.HarnessVersion, f.Session
		m["capabilities"] = f.Capabilities
		if len(f.Access) > 0 {
			m["access"] = f.Access
		}
	case *wire.Prompt:
		m["turn"] = f.Turn
		sized(m, "text", f.Text, a.opts.Content)
		m["attachments"] = len(f.Attachments)
		m["structured_output"] = len(f.OutputSchema) > 0
		if f.Tools != nil {
			m["only_tools"] = *f.Tools
		}
	case *wire.Cancel:
		m["turn"] = f.Turn
	case *wire.Close:

	case *wire.Tool:
		m["turn"], m["id"], m["name"], m["host"], m["phase"] = f.Turn, f.ID, f.Name, f.Host, f.Phase
		if f.Phase == wire.ToolStarted {
			a.args(m, "args", f.Name, f.Args)
		} else {
			m["is_error"] = f.IsError
			sized(m, "result", f.Result, a.opts.Content)
		}
	case *wire.HostToolRequest:
		m["id"], m["turn"], m["name"] = f.ID, f.Turn, f.Name
		if f.ToolCall != "" {
			m["tool_call"] = f.ToolCall
		}
		a.args(m, "args", f.Name, f.Args)
	case *wire.HostToolResponse:
		m["id"] = f.ID
		if f.Error != "" {
			m["error"] = f.Error
		} else {
			n := len(f.Result)
			for _, c := range f.Content {
				n += len(c.Text)
				if c.Image != nil {
					n += len(c.Image.Data)
				}
			}
			m["result_bytes"] = n
			if a.opts.Content {
				raw(m, "result", f.Result)
				if len(f.Content) > 0 {
					// Images are recorded as placeholders, never as data.
					m["result"] = wire.ContentText(f.Content)
				}
			}
		}

	case *wire.ApprovalRequest:
		m["id"], m["turn"], m["tool"], m["host"], m["tool_call"] = f.ID, f.Turn, f.Tool, f.Host, f.ToolCall
		a.approval(f.ID, f.Tool, false)
		a.args(m, "args", f.Tool, f.Args)
		if f.Reason != "" {
			m["reason"] = f.Reason
		}
	case *wire.ApprovalDecision:
		m["id"], m["decision"] = f.ID, f.Decision
		if f.Basis != "" {
			m["basis"] = f.Basis
		}
		if f.Subject != "" {
			m["subject"] = f.Subject
		}
		a.args(m, "changed_args", a.approval(f.ID, "", true), f.Args)
		if f.Message != "" {
			m["message"] = f.Message
		}
	case *wire.ApprovalCancel:
		m["id"] = f.ID
		a.approval(f.ID, "", true)

	case *wire.TurnComplete:
		m["turn"], m["status"] = f.Turn, f.Status
		sized(m, "text", f.Text, a.opts.Content)
		if f.Error != "" {
			m["error"], m["error_kind"] = f.Error, f.ErrorKind
		}
		if f.Usage != nil {
			m["usage"] = f.Usage
		}
		if f.CostUSD > 0 {
			m["cost_usd"] = f.CostUSD
		}
		m["duration_ms"] = f.DurationMS
		if len(f.Denied) > 0 {
			m["denied"] = f.Denied
		}
	case *wire.Error:
		m["kind"], m["message"], m["fatal"] = f.Kind, f.Message, f.Fatal

	case *BudgetExceeded:
		m["turn"], m["limit"], m["cancelled"] = f.Turn, f.Limit, f.Cancelled
	case *Exit:
		m["expected"] = f.Expected
		if f.Err != nil {
			m["error"] = f.Err.Error()
		}

	case *wire.Unknown:
		m["bytes"] = len(f.Raw)
		if f.Err != nil {
			m["error"] = f.Err.Error()
		}
	}
	return m
}

// Frame records one frame. It implements [Observer].
func (a *AuditLog) Frame(dir Direction, f wire.Frame) {
	data := a.describe(f)
	if data == nil {
		return
	}
	now := time.Now
	if a.opts.Now != nil {
		now = a.opts.Now
	}
	rec := auditRecord{Type: f.FrameType(), Data: data, Time: now().UTC().Format(time.RFC3339Nano)}
	switch dir {
	case ToWorker:
		rec.Dir = "to_worker"
	case FromWorker:
		rec.Dir = "from_worker"
	default:
		rec.Dir = "local"
	}
	if len(data) == 0 {
		rec.Data = nil
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err != nil {
		return
	}
	a.seq++
	rec.Seq, rec.Prev = a.seq, a.prev
	line, err := json.Marshal(rec)
	if err != nil {
		a.err = err
		return
	}
	sum := sha256.Sum256(line)
	if _, err := a.w.Write(append(line, '\n')); err != nil {
		a.err = err
		return
	}
	a.prev = hex.EncodeToString(sum[:])
}

// ErrAuditTampered is wrapped by the errors of [VerifyAuditLog].
var ErrAuditTampered = errors.New("brainbox: audit log does not verify")

// VerifyAuditLog reads an audit log and checks that its records are in
// sequence and that each one names the hash of the one before. It returns
// the number of records and the hash of the last one, to compare with a
// stored [AuditLog.Head]. An empty log verifies. So does a log cut off after
// a complete record, or one whose last record was altered: only comparing
// the returned head with a stored one catches those.
func VerifyAuditLog(r io.Reader) (records int, head string, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, wire.DefaultMaxLineBytes)
	prev := ""
	for sc.Scan() {
		line := bytes.TrimRight(sc.Bytes(), "\r")
		if len(line) == 0 {
			continue
		}
		var rec struct {
			Seq  int    `json:"seq"`
			Prev string `json:"prev"`
		}
		if err := json.Unmarshal(line, &rec); err != nil {
			return records, prev, fmt.Errorf("%w: record %d is not JSON", ErrAuditTampered, records+1)
		}
		if rec.Seq != records+1 {
			return records, prev, fmt.Errorf("%w: expected record %d, found %d", ErrAuditTampered, records+1, rec.Seq)
		}
		if rec.Prev != prev {
			return records, prev, fmt.Errorf("%w: record %d does not follow the record before it", ErrAuditTampered, rec.Seq)
		}
		sum := sha256.Sum256(line)
		prev = hex.EncodeToString(sum[:])
		records++
	}
	return records, prev, sc.Err()
}

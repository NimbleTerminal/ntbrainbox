// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"bytes"
	"encoding/json"
	"io"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// maxHostGrants bounds the approvals a session holds for calls that have
// not arrived yet. A worker that asks and never calls loses its oldest.
const maxHostGrants = 1024

// hostGrant is one approval of a host tool call that has not been used.
type hostGrant struct {
	tool     string
	toolCall string
	args     json.RawMessage // what was approved, and so what runs
	canon    string
}

// grantLocked records that one call of a host tool was approved. changed is
// the decision's replacement arguments, if it had any. s.mu is held.
func (s *Session) grantLocked(req *wire.ApprovalRequest, changed json.RawMessage) {
	if !req.Host {
		return
	}
	args := req.Args
	if len(changed) > 0 {
		args = changed
	}
	args = bytes.Clone(args)
	if len(s.grants) >= maxHostGrants {
		s.grants = s.grants[1:]
	}
	s.grants = append(s.grants, hostGrant{tool: req.Tool, toolCall: req.ToolCall, args: args, canon: canonArgs(args)})
}

// admitHostTool decides whether a host tool request may run, and with which
// arguments. A read-only tool runs as asked. Any other registered tool runs
// only against an approval this session gave for that tool and those
// arguments, which the call uses up; the arguments that run are the approved
// ones. The session checks this itself because the worker that asked is
// outside the host's trust: its own gate is a courtesy, not the control.
func (s *Session) admitHostTool(req *wire.HostToolRequest) (args json.RawMessage, ok bool) {
	spec, known := s.cfg.Tools.Lookup(req.Name)
	if !known || spec.ReadOnly {
		// An unknown tool fails in the registry, with a message that says so.
		return req.Args, true
	}
	canon := canonArgs(req.Args)
	s.mu.Lock()
	defer s.mu.Unlock()
	found := -1
	for i, g := range s.grants {
		if g.tool != req.Name || g.canon != canon {
			continue
		}
		if found < 0 {
			found = i
		}
		if req.ToolCall != "" && g.toolCall == req.ToolCall {
			found = i
			break
		}
	}
	if found < 0 {
		s.meter.stats.HostToolsRefused++
		return nil, false
	}
	args = s.grants[found].args
	s.grants = append(s.grants[:found], s.grants[found+1:]...)
	return args, true
}

// canonArgs returns a tool's arguments in one spelling, so that the same
// JSON value written two ways compares equal. No arguments are the empty
// object. Text that is not one JSON value is compared as it stands.
func canonArgs(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return "{}"
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return string(raw)
	}
	if _, err := dec.Token(); err != io.EOF {
		return string(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

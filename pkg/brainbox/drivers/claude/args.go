// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// This file is the only place that knows the CLI's flag names, so a CLI
// change touches one file. NOTES.md records what each flag was verified to do.

// Config keys this driver reads from [wire.Init.Config].
const (
	// ConfigBuiltinTools names further tools of the CLI's own to enable, by
	// the CLI's names, as a comma-separated list ("Monitor,ToolSearch").
	// Prefer the access categories of [wire.Init.Access], which mean the
	// same thing for every harness; this is the escape hatch for a tool no
	// category covers. Enabling tools that write or run commands in a
	// direct session gives the agent the user's own rights.
	ConfigBuiltinTools = "builtin_tools"
)

// accessTools maps each access category onto the CLI's own tools, as named
// by CLI 2.1.325. The CLI silently drops a name it does not know, so the
// driver checks the first turn's tool list against what it asked for.
var accessTools = map[wire.Access][]string{
	wire.AccessReadFiles:   {"Read", "Grep", "Glob"},
	wire.AccessWriteFiles:  {"Edit", "Write", "NotebookEdit"},
	wire.AccessRunCommands: {"Bash"},
	wire.AccessFetch:       {"WebFetch"},
	wire.AccessWebSearch:   {"WebSearch"},
	// wire.AccessSubagents is deliberately absent: see NOTES.md 1.12. With
	// the CLI's subagent tool on, a background subagent ends in a second
	// result for one prompt, which this driver cannot yet tell apart from
	// the result of the next prompt. Until it can, the category is not
	// enabled and Ready.Access says so.
}

var serverNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// builtinTools returns the CLI tools to enable and the access categories
// they came from, in a stable order.
func (l launch) builtinTools() (tools []string, granted []wire.Access) {
	seen := map[string]bool{}
	add := func(name string) {
		if name = strings.TrimSpace(name); name != "" && !seen[name] {
			seen[name] = true
			tools = append(tools, name)
		}
	}
	for _, cat := range wire.AllAccess {
		if names := accessTools[cat]; len(names) > 0 && slices.Contains(l.init.Access, cat) {
			granted = append(granted, cat)
			for _, name := range names {
				add(name)
			}
		}
	}
	for name := range strings.SplitSeq(l.init.Config[ConfigBuiltinTools], ",") {
		add(name)
	}
	return tools, granted
}

// mcpConfig returns the value of the CLI's MCP configuration: the host tool
// servers, served over the control channel, plus the external servers the
// host granted.
func (l launch) mcpConfig() (map[string]any, error) {
	servers := map[string]any{}
	for _, name := range l.tools.serverNames() {
		// Nothing listens on a port or socket for these.
		servers[name] = map[string]string{"type": "sdk", "name": name}
	}
	for _, s := range l.init.MCPServers {
		if !serverNameRE.MatchString(s.Name) {
			return nil, fmt.Errorf("MCP server name %q must be lower-case letters, digits and underscores", s.Name)
		}
		if _, taken := servers[s.Name]; taken {
			return nil, fmt.Errorf("MCP server %q has the same name as a host tool namespace or another server", s.Name)
		}
		switch {
		case s.Command != "" && s.URL == "":
			entry := map[string]any{"type": "stdio", "command": s.Command, "args": append([]string{}, s.Args...)}
			if len(s.Env) > 0 {
				entry["env"] = s.Env
			}
			servers[s.Name] = entry
		case s.URL != "" && s.Command == "":
			entry := map[string]any{"type": "http", "url": s.URL}
			if len(s.Headers) > 0 {
				entry["headers"] = s.Headers
			}
			servers[s.Name] = entry
		default:
			return nil, fmt.Errorf("MCP server %q needs exactly one of a command and a URL", s.Name)
		}
	}
	return servers, nil
}

// defaultServer is the tool server for host tools with a one-part name.
const defaultServer = "host"

// toolName is one host tool as this driver presents it to the CLI.
type toolName struct {
	host   string // wire.ToolSpec.Name, e.g. "chart.zoom"
	server string // MCP server, e.g. "chart"
	tool   string // tool on that server, e.g. "zoom"
}

// cli returns the CLI's name for the tool: "mcp__<server>__<tool>".
func (n toolName) cli() string { return "mcp__" + n.server + "__" + n.tool }

// splitToolName maps a host tool name onto a server and tool. A two-part
// name's first part is the server; a one-part name goes on the default
// server.
func splitToolName(host string) toolName {
	if server, tool, ok := strings.Cut(host, "."); ok {
		return toolName{host: host, server: server, tool: tool}
	}
	return toolName{host: host, server: defaultServer, tool: host}
}

// toolTable is the two-way mapping between host tool names and CLI names.
type toolTable struct {
	specs   map[string]wire.ToolSpec // by host name
	byCLI   map[string]toolName      // by CLI name
	servers map[string][]toolName    // by server, in spec order
}

func newToolTable(specs []wire.ToolSpec) (*toolTable, error) {
	t := &toolTable{specs: map[string]wire.ToolSpec{}, byCLI: map[string]toolName{}, servers: map[string][]toolName{}}
	for _, s := range specs {
		n := splitToolName(s.Name)
		if n.server == "" || n.tool == "" {
			return nil, fmt.Errorf("tool name %q has an empty part", s.Name)
		}
		if len(n.cli()) > 64 {
			return nil, fmt.Errorf("tool name %q is too long for this harness", s.Name)
		}
		if other, dup := t.byCLI[n.cli()]; dup {
			return nil, fmt.Errorf("tools %q and %q would have the same name in this harness", other.host, s.Name)
		}
		t.specs[s.Name] = s
		t.byCLI[n.cli()] = n
		t.servers[n.server] = append(t.servers[n.server], n)
	}
	return t, nil
}

func (t *toolTable) serverNames() []string {
	names := make([]string, 0, len(t.servers))
	for name := range t.servers {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// launch is everything needed to start the CLI for one session.
type launch struct {
	init      *wire.Init
	tools     *toolTable
	sessionID string // a fresh id; ignored when init.Resume is set
}

// args returns the CLI arguments.
func (l launch) args() ([]string, error) {
	a := []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--include-partial-messages",
		// Approval requests come to us on the control channel.
		"--permission-prompt-tool", "stdio",
		// The agent sees only what this session gives it: none of the
		// user's own MCP servers, settings, hooks, plugins or skills.
		"--strict-mcp-config",
		"--setting-sources", "",
		"--disable-slash-commands",
	}

	builtin, _ := l.builtinTools()
	a = append(a, "--tools", strings.Join(builtin, ","))

	servers, err := l.mcpConfig()
	if err != nil {
		return nil, err
	}
	if len(servers) > 0 {
		b, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return nil, err
		}
		a = append(a, "--mcp-config", string(b))

		// Read-only host tools run without asking. Everything else asks,
		// including every tool of a granted external server.
		var allowed []string
		for _, server := range l.tools.serverNames() {
			for _, n := range l.tools.servers[server] {
				if l.tools.specs[n.host].ReadOnly {
					allowed = append(allowed, n.cli())
				}
			}
		}
		if len(allowed) > 0 {
			a = append(a, "--allowedTools")
			a = append(a, allowed...)
		}
	}

	if l.init.Model != "" {
		a = append(a, "--model", l.init.Model)
	}
	if l.init.MaxCostUSD > 0 {
		a = append(a, "--max-budget-usd", strconv.FormatFloat(l.init.MaxCostUSD, 'f', -1, 64))
	}
	if l.init.SystemPrompt != "" {
		a = append(a, "--append-system-prompt", l.init.SystemPrompt)
	}
	if l.init.Resume != "" {
		a = append(a, "--resume", l.init.Resume)
	} else {
		a = append(a, "--session-id", l.sessionID)
	}
	return a, nil
}

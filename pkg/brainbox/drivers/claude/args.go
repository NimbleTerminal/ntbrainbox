// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// This file is the only place that knows the CLI's flag names, so a CLI
// change touches one file. NOTES.md records what each flag was verified to do.

// Config keys this driver reads from [wire.Init.Config].
const (
	// ConfigBuiltinTools names the harness's own tools to enable, as a
	// comma-separated list ("Read,Grep"), or "default" for its standard
	// set. Absent or empty means none: the agent has only the host-bridged
	// tools. Enabling tools that write or run commands in a direct session
	// gives the agent the user's own rights.
	ConfigBuiltinTools = "builtin_tools"
)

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

	builtin := strings.TrimSpace(l.init.Config[ConfigBuiltinTools])
	a = append(a, "--tools", builtin)

	if servers := l.tools.serverNames(); len(servers) > 0 {
		// Host tools are served over the control channel: nothing listens
		// on a port or socket.
		cfg := map[string]map[string]map[string]string{"mcpServers": {}}
		for _, name := range servers {
			cfg["mcpServers"][name] = map[string]string{"type": "sdk", "name": name}
		}
		b, err := json.Marshal(cfg)
		if err != nil {
			return nil, err
		}
		a = append(a, "--mcp-config", string(b))

		// Read-only host tools run without asking. Everything else asks.
		var allowed []string
		for _, server := range servers {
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

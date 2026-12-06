# ntbrainbox

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
-->

A Go library that runs an AI agent harness as a worker and gives the host one way to talk to
it, whichever harness it is and wherever it runs.

**Status: early and private; not for use yet.** The protocol, the session, host tools and
three drivers work unconfined. Confinement works on macOS and is not yet verified on Linux.
See `DECISIONS.md` B1 for the exact state.

| Module | License | What it provides |
|---|---|---|
| [`nimbleterminal.dev/ntbrainbox`](.) | Dual (`AGPL-3.0-only` with Linking Exception, or Commercial) | Confinement on `ntconfine`: `Confined`, a launcher that boxes a worker, and `ServeProxy`, the host-owned proxy that is a boxed worker's only way out |
| [`nimbleterminal.dev/ntbrainbox/pkg/brainbox`](./pkg/brainbox) | [MIT](./pkg/brainbox/LICENSE) | The frame protocol, `Session`, host tools, the worker framework, drivers, and an unconfined launcher |

```go
tools := brainbox.NewHostTools()
_ = brainbox.RegisterFunc(tools,
    wire.ToolSpec{Name: "chart.zoom", Description: "Zoom the chart to a time range."},
    func(ctx context.Context, a ZoomArgs) (any, error) { return chart.Zoom(a.From, a.To) })

s, err := brainbox.Start(ctx, brainbox.Config{
    Launcher: brainbox.Direct(claude.New(claude.Options{})), // unconfined
    Tools:    tools,
})
defer s.Close()

turn, _ := s.Prompt(ctx, brainbox.Prompt{Text: "What happened at 14:32?"})
for f := range s.Events() {
    switch f := f.(type) {
    case *wire.TextDelta:       fmt.Print(f.Text)
    case *wire.ApprovalRequest: _ = s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce})
    case *wire.TurnComplete:    return
    }
}
```

A host that wants only the answer can skip the event loop. `Ask` runs one turn to its
end, cancels it if `ctx` ends first, and returns the turn's `*wire.TurnComplete`; set
`Config.ApprovalHandler` if any tool needs approval, since `Ask` reads the events itself:

```go
tc, err := s.Ask(ctx, brainbox.Prompt{Text: "What happened at 14:32?"})
if err != nil {
    return err // ctx.Err(), a *brainbox.TurnError, or one wrapping brainbox.ErrClosed
}
fmt.Println(tc.Text)
```

A host tool can also return what the model should see. Return a `brainbox.Content` (or a
`[]brainbox.Content`, or a bare `brainbox.Image`) instead of a JSON value, and a harness that
can show images (Claude Code) shows it. Other drivers get the text and, for each image, a
placeholder such as `[image omitted: image/png, 2048 bytes]`:

```go
func(ctx context.Context, a SnapArgs) (any, error) {
    return []brainbox.Content{
        {Text: "the chart at 14:32"},
        {Image: &brainbox.Image{MediaType: "image/png", Data: png}},
    }, nil
}
```

Packages in `pkg/brainbox`:

| Package | What it is |
|---|---|
| `brainbox` | `Session`, `HostTools`, launchers, approval and observer hooks |
| `wire` | The frame protocol: one JSON object per line, both directions (fd 3 when confined) |
| `worker` | The worker side: `Driver` and `Serve` |
| `drivers/claude` | Driver for the Claude Code CLI, using the user's own install and login |
| `drivers/fantasy` | Driver for an in-process agent on Charm's Fantasy library, with any model the application supplies. Its own module. |
| `drivers/ds4` | Driver for the ds4 local inference engine through ds4go: the model runs in the worker, with no API or network. Its own module. |

Cost control and auditing, for any driver:

- `Config.Budget` caps cost, turns, tool calls per turn and turn time. The host enforces it.
- `Session.Stats()` reports turns, tokens, cost, tool calls and approvals so far.
- `NewAuditLog` records what the agent did as tamper-evident JSON lines.

Running a worker in a box (root module):

```go
proxy, _ := ntbrainbox.ServeProxy(map[string]ntbrainbox.Upstream{
    "models": {URL: "https://api.example.com/v1", Headers: map[string]string{"Authorization": "Bearer " + key}},
})
defer proxy.Close()

s, err := brainbox.Start(ctx, brainbox.Config{
    Launcher: ntbrainbox.Confined(ntbrainbox.BoxOptions{
        WorkerPath:  "/opt/app/ntbrainbox-fantasy-worker",
        WorkerArgs:  []string{"-model", "some-model", "-proxy-socket", proxy.Path()},
        Workspace:   "/work/project",
        ProxySocket: proxy.Path(), // omit for a box with no network at all
    }),
    Tools: tools,
})
```

The worker can read and write the workspace and a private scratch directory, reach the
named upstream through the proxy, and nothing else. The API key stays in the host.

How access is decided:

- A host tool marked read-only runs without asking. Every other host tool call needs approval.
- The agent gets none of its harness's own tools unless the host grants a category
  (`read_files`, `write_files`, `run_commands`, `fetch`, `web_search`, `subagents`). The
  categories mean the same for every driver.
- External MCP servers are granted by name, never inherited from the user's setup.
- A turn can be narrowed to a subset of the host tools, where the driver supports it.
- `Direct` runs with no sandbox: the harness has the user's own rights, so the tools it is
  given are the whole of the protection. `Confined` adds the OS sandbox.

Building the root module needs `ntconfine` checked out beside this repository on its
`agent-gpu` branch (`DECISIONS.md` B2). The MIT module does not.

## License

- The root module is dual-licensed: `AGPL-3.0-only` with the NimbleTerminal Open-Source
  Linking Exception (see [`LICENSE`](LICENSE)), or a commercial license from Neomantra Corp.
  (see [`LICENSE-COMMERCIAL.md`](LICENSE-COMMERCIAL.md)).
- [`pkg/brainbox`](./pkg/brainbox) is under the [MIT License](./pkg/brainbox/LICENSE) and never
  imports the root module. Running an agent unconfined, writing a driver, and writing a
  worker need only the MIT module.

## Development

```
task check    # format, vet, tests with the race detector
task fuzz     # run the parser fuzzers briefly
task live     # run the driver against the real CLI (uses your login, costs a little)
```

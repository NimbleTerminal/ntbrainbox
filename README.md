# ntbrainbox

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
-->

A Go library that runs an AI agent harness as a worker and gives the host one way to talk to
it, whichever harness it is and wherever it runs.

**Status: early and private; not for use yet.** The protocol, the session, host
tools and one driver work unconfined. Confinement on `ntconfine` is not built yet. See
`DECISIONS.md` B1 for the exact state.

```go
tools := ntbrainbox.NewHostTools()
_ = ntbrainbox.RegisterFunc(tools,
    wire.ToolSpec{Name: "chart.zoom", Description: "Zoom the chart to a time range."},
    func(ctx context.Context, a ZoomArgs) (any, error) { return chart.Zoom(a.From, a.To) })

s, err := ntbrainbox.Start(ctx, ntbrainbox.Config{
    Launcher: ntbrainbox.Direct(claude.New(claude.Options{})), // unconfined
    Tools:    tools,
})
defer s.Close()

turn, _ := s.Prompt(ctx, ntbrainbox.Prompt{Text: "What happened at 14:32?"})
for f := range s.Events() {
    switch f := f.(type) {
    case *wire.TextDelta:       fmt.Print(f.Text)
    case *wire.ApprovalRequest: _ = s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce})
    case *wire.TurnComplete:    return
    }
}
```

| Package | What it is |
|---|---|
| `ntbrainbox` | `Session`, `HostTools`, launchers, approval and observer hooks |
| `wire` | The frame protocol: one JSON object per line, both directions (fd 3 when confined) |
| `worker` | The worker side: `Driver` and `Serve` |
| `drivers/claude` | Driver for the Claude Code CLI, using the user's own install and login |

How access is decided:

- A host tool marked read-only runs without asking. Every other host tool call needs approval.
- A driver gives the agent none of its harness's own tools unless the host opts in.
- `Direct` runs with no sandbox: the harness has the user's own rights, so the tools it is
  given are the whole of the protection.

## License

Dual-licensed: `AGPL-3.0-only` with the NimbleTerminal Open-Source Linking Exception (see
[`LICENSE`](LICENSE)), or a commercial license from Neomantra Corp. (see
[`LICENSE-COMMERCIAL.md`](LICENSE-COMMERCIAL.md)).

## Development

```
task check    # format, vet, tests with the race detector
task fuzz     # run the parser fuzzers briefly
task live     # run the driver against the real CLI (uses your login, costs a little)
```

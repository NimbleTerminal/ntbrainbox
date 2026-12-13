# ntbrainbox — Agent harness sessions and sandboxing for Nimble Terminal

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
-->

<p>
    <a href="https://github.com/NimbleTerminal/ntbrainbox/tags"><img src="https://img.shields.io/github/tag/NimbleTerminal/ntbrainbox.svg" alt="Latest Release"></a>
    <a href="https://pkg.go.dev/nimbleterminal.dev/ntbrainbox"><img src="https://pkg.go.dev/badge/nimbleterminal.dev/ntbrainbox.svg" alt="Go Reference"></a>
    <a href="https://github.com/NimbleTerminal/ntbrainbox/actions/workflows/ci.yml"><img src="https://github.com/NimbleTerminal/ntbrainbox/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
    <a href="./CODE_OF_CONDUCT.md"><img src="https://img.shields.io/badge/Contributor%20Covenant-2.1-4baaaa.svg" alt="Code Of Conduct"></a>
</p>

`ntbrainbox` (`nimbleterminal.dev/ntbrainbox`) is a Go library that runs an AI agent harness
as a worker and gives the host one way to talk to it, whichever harness it is and wherever
it runs. With [`ntconfine`](https://github.com/NimbleTerminal/ntconfine) it can run that
worker in an OS sandbox.

**Status: first release, v0.1.0. The API can still change before v1.0;
[`CHANGELOG.md`](CHANGELOG.md) says what does.** What has been checked and what has not:

- **Checked on macOS and Linux**: the protocol, the session, host tools and the three
  drivers, unconfined, by tests under the race detector. The Claude Code driver is also
  checked against the real CLI on macOS by an opt-in test (`task live`).
- **Checked on macOS and Linux**: a box with no network. A boxed worker reads and writes
  its workspace and scratch directory and nothing outside them, and cannot open a
  connection. Linux here is aarch64 on a 7.0 kernel in Docker (`task test-linux`).
- **Checked on macOS only**: a box whose one way out is the host's proxy, including the
  Fantasy worker run end to end in it. On Linux this needs a 7.1 or newer kernel, and
  these tests have not been run on one. `ntconfine`'s own tests of the rule they depend on
  have.
- **Checked on one Linux machine**: a ds4 model on the GPU in a box (NVIDIA, aarch64). GPU
  in a box on macOS is checked with a compute pass, not with a model.
- **Checked in CI on every push**: all four modules on Linux x86-64 and macOS arm64, with
  the sandbox required. On the Linux runner the proxy-box tests still need a 7.1 kernel and
  skip without one.
- **Not checked**: Windows, beyond that it compiles. The ds4 driver does not build for
  Windows, because `ds4go` does not.
- **Not reviewed**: the license texts, as texts for this module, by a lawyer.

`DECISIONS.md` B1 has the exact state of each part.

| Module | Go | License | What it provides |
|---|---|---|---|
| [`nimbleterminal.dev/ntbrainbox`](.) | 1.26 | Dual (`AGPL-3.0-only` with Linking Exception, or Commercial) | Confinement on `ntconfine`: `Confined`, a launcher that boxes a worker, and `ServeProxy`, the host-owned proxy that is a boxed worker's only way out |
| [`nimbleterminal.dev/ntbrainbox/pkg/brainbox`](./pkg/brainbox) | 1.26 | [MIT](./pkg/brainbox/LICENSE) | The frame protocol, `Session`, host tools, the worker framework, the Claude Code driver, and an unconfined launcher |
| [`.../pkg/brainbox/drivers/fantasy`](./pkg/brainbox/drivers/fantasy) | 1.27.4 | [MIT](./pkg/brainbox/drivers/fantasy/LICENSE) | Driver for an agent on Charm's Fantasy library, and its worker program |
| [`.../pkg/brainbox/drivers/ds4`](./pkg/brainbox/drivers/ds4) | 1.26.2 | [MIT](./pkg/brainbox/drivers/ds4/LICENSE) | Driver for the ds4 local inference engine, and its worker program |

Each module is versioned and tagged on its own, and a program takes only the ones it imports:

```
go get nimbleterminal.dev/ntbrainbox/pkg/brainbox@latest   # sessions, tools, the Claude Code driver
go get nimbleterminal.dev/ntbrainbox@latest                # confinement
```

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
`Config.Approve` if any tool needs approval, since `Ask` reads the events itself:

```go
tc, err := s.Ask(ctx, brainbox.Prompt{Text: "What happened at 14:32?"})
if err != nil {
    return err // ctx.Err(), a *brainbox.TurnError, or one wrapping brainbox.ErrClosed
}
fmt.Println(tc.Text)
```

`Direct` holds one driver, and a driver serves one session. A host that starts a session
more than once, for a restart or a new conversation, keeps one launcher made with
`DirectFunc` and passes it to every `Start`:

```go
launcher := brainbox.DirectFunc(func() worker.Driver { return claude.New(claude.Options{}) })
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
- `NewAuditLog` records what the agent did as tamper-evident JSON lines. Tool arguments
  are recorded as given unless `AuditOptions.RedactArgs` removes what must not be kept.

The snippets above are compiled and run as examples in
[`pkg/brainbox/example_test.go`](./pkg/brainbox/example_test.go).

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

- A host tool marked read-only runs without asking. Every other host tool call needs
  approval, and the session checks that for itself: a worker that asks for the tool without
  an approval for that call, with those arguments, is refused.
- The agent gets none of its harness's own tools unless the host grants a category
  (`read_files`, `write_files`, `run_commands`, `fetch`, `web_search`, `subagents`). The
  categories mean the same for every driver.
- External MCP servers are granted by name, never inherited from the user's setup.
- A turn can be narrowed to a subset of the host tools, where the driver supports it.
- `Direct` runs with no sandbox: the harness has the user's own rights, so the tools it is
  given are the whole of the protection. `Confined` adds the OS sandbox.

On Linux, confinement needs the `ntconfine-stage` program beside the host program, or its
path in `BoxOptions.StagePath`. macOS needs nothing extra.

## Development

```
task check    # format, tidy, notices, vet, tests with the race detector
task fuzz     # run the parser fuzzers briefly
task live     # run the driver against the real CLI (uses your login, costs a little)
task notices  # regenerate each module's THIRD_PARTY_NOTICES.md after a dependency change
```

`task check` builds each module by itself, as a program that imports it would. `go.work`
joins the four for editing and for `task test-workspace`. Releasing is in `DECISIONS.md` B2.

Repository invariants and build rules are documented in [AGENTS.md](./AGENTS.md).

## Open Collaboration

Contributions and feedback are welcome. Please follow our
[Code of Conduct](./CODE_OF_CONDUCT.md), and report security issues privately as
described in [SECURITY.md](./SECURITY.md).

- [Report an issue](https://github.com/NimbleTerminal/ntbrainbox/issues)
- [Submit a pull request](https://github.com/NimbleTerminal/ntbrainbox/pulls)

## License

Copyright (c) 2026 [Neomantra Corp](https://www.neomantra.com). All rights reserved.

`ntbrainbox` is dual-licensed (`AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial`), with the session, protocol, worker framework and drivers in [`pkg/brainbox`](./pkg/brainbox), [`pkg/brainbox/drivers/fantasy`](./pkg/brainbox/drivers/fantasy) and [`pkg/brainbox/drivers/ds4`](./pkg/brainbox/drivers/ds4) available under the [MIT License](./pkg/brainbox/LICENSE). The MIT modules never import the root module, so running an agent unconfined, writing a driver, and writing a worker need only them.

1. **Open-Source & Local CLI/Desktop Use:** Licensed under the **GNU Affero General Public License v3.0 only (`AGPL-3.0-only`)** with the **NimbleTerminal Open-Source Linking Exception (AGPLv3 Section 7)** in [`LICENSE`](./LICENSE), allowing MIT-licensed modules from the `NimbleTerminal`, `NimbleMarkets`, and `wethinkt` organizations (including `ntbridle`) to import and link `ntbrainbox` directly for local CLI and desktop execution while remaining MIT-licensed.
2. **Cloud, Hosted Sandbox & Closed-Source OEM Use:** Deploying, hosting, streaming, or executing `ntbrainbox` (or tools powered by it) inside a commercial hosted service, remote terminal/multiplexer service, cloud AI agent sandbox, multi-tenant server, or closed-source commercial product requires either full **AGPLv3 Section 13** Corresponding Source disclosure of the covered work or a **Commercial OEM & Enterprise License from Neomantra Corp.** (see [`LICENSE-COMMERCIAL.md`](./LICENSE-COMMERCIAL.md) or contact `licensing@nimbleterminal.com`). A commercially licensed host can verify its key with `ntbrainbox.CheckCommercialLicense`; nothing refuses to run without one.

Dependency notices are listed in each module's `THIRD_PARTY_NOTICES.md`: [root](./THIRD_PARTY_NOTICES.md), [`pkg/brainbox`](./pkg/brainbox/THIRD_PARTY_NOTICES.md), [`drivers/fantasy`](./pkg/brainbox/drivers/fantasy/THIRD_PARTY_NOTICES.md), [`drivers/ds4`](./pkg/brainbox/drivers/ds4/THIRD_PARTY_NOTICES.md).

----
Made with :heart: and :fire: by the team behind [Nimble Terminal](https://nimbleterminal.dev).

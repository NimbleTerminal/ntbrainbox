# `ntbrainbox` CHANGELOG

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
-->

What changed in each release, written for someone deciding whether and how to upgrade. It
is kept by hand: add a line under **Unreleased** with every change a user would notice,
in the same change, and when a release is cut, rename that section to the version and date.

The repository holds four Go modules, each tagged on its own, and each release has a
section for each module that changed:

| Module | Tag |
|---|---|
| `nimbleterminal.dev/ntbrainbox` | `vX.Y.Z` |
| `nimbleterminal.dev/ntbrainbox/pkg/brainbox` | `pkg/brainbox/vX.Y.Z` |
| `nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/fantasy` | `pkg/brainbox/drivers/fantasy/vX.Y.Z` |
| `nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/ds4` | `pkg/brainbox/drivers/ds4/vX.Y.Z` |

Until v1.0 the Go API and the frame protocol may change between minor versions. Breaking
changes are listed under **Breaking**, with what a caller needs to change.

## v0.2.0 (2027-01-01)

All four modules need Go 1.27. The Fantasy driver still needs 1.27.4.

### `ntbrainbox`

- **Needs `ntconfine` v0.5.0**, up from v0.4.0. What a boxed worker may do is unchanged.

### `pkg/brainbox/drivers/fantasy`

- **Fantasy v0.48.6**, up from v0.48.4.

## v0.1.0 (2026-12-13)

The first release. What has been checked and what has not is in [`README.md`](./README.md);
the reasoning behind each part is in [`DECISIONS.md`](./DECISIONS.md).

### `pkg/brainbox` (MIT)

Needs Go 1.26. One dependency, `github.com/google/jsonschema-go`.

- **Sessions.** `Start` brings up a worker through a `Launcher` and returns a `Session`:
  `Prompt`, `Cancel`, `Decide`, `Events`, `Stats`, `Close`. One turn runs at a time.
  `Session.Ask` runs one turn to its end and returns its `*wire.TurnComplete`, for a host
  that wants the answer and not the events.
- **Launchers.** `Direct` runs a driver in the host process with no sandbox, for one
  session. `DirectFunc` takes the function that makes the driver, so one launcher serves
  every session a host starts.
- **Host tools.** `HostTools`, `Register` and `RegisterFunc`, which infers the argument
  schema from a Go type. A tool can return JSON, or text and images (`Content`, `Image`)
  for a harness that can show them. A tool that is not read-only needs approval on every
  call, and the session enforces that itself: it runs such a call only against an approval
  it gave for that tool and those arguments, once, within the turn that asked. A worker
  that skips asking is refused and counted in `Stats.HostToolsRefused`. `ToolGrant` gives
  a revocable set of tools to a caller outside the session.
- **Approvals and observers.** `Config.Approve` answers approval requests, or they arrive
  on `Events`. "Allow for this session" is remembered by the host. `Config.Observer` sees
  every frame in both directions.
- **Access grants.** The agent gets none of its harness's own tools unless the host grants
  a category: `read_files`, `write_files`, `run_commands`, `fetch`, `web_search`,
  `subagents`. External MCP servers are granted by name. `Prompt.OnlyTools` narrows the
  host tools for one turn.
- **Budgets and totals.** `Config.Budget` caps cost, turns, tool calls per turn and turn
  time. `Session.Stats` reports turns, tokens, cost, tool calls and approvals.
- **Audit log.** `NewAuditLog` writes what the agent did as hash-chained JSON lines, and
  `VerifyAuditLog` detects an edited, removed or reordered record. Text is recorded only
  with `AuditOptions.Content`. `AuditOptions.RedactArgs` lets the host replace or drop tool
  arguments before they are recorded.
- **Package `wire`**: the frame protocol, one JSON object per line.
- **Package `worker`**: the worker side, `Driver` and `Serve`, and `ToolGate`, the one path
  from an agent loop inside a driver to the host's tools.
- **Package `drivers/claude`**: a driver for the Claude Code CLI, using the user's own
  install and login. It supports resuming a session, thoughts, usage and granted MCP
  servers, and shows the model images a host tool returns. `Options.SkipAuthCheck` leaves
  out the login check before each start.

Known and not closed:

- **Direct sessions have no sandbox.** With `write_files` or `run_commands` granted, the
  agent has the user's own rights, limited only by approvals.
- **Tokens and cost are what the worker reported.**

### `pkg/brainbox/drivers/fantasy` (MIT)

Needs Go 1.27.4, because Fantasy does.

- A driver for an in-process agent on Charm's Fantasy library (v0.48.4), with any model
  the application supplies. It has no tools of its own, supports per-turn tool narrowing
  and attachments, and refuses external MCP servers. `Options.ToolImages` passes a host
  tool's images to the model, off by default.
- `cmd/ntbrainbox-fantasy-worker`: the driver as a worker program, to run in a box and
  reach its model through the host's proxy.

### `pkg/brainbox/drivers/ds4` (MIT)

Needs Go 1.26.2.

- A driver for the ds4 local inference engine through `ds4go` (v0.13.0): the model runs in
  the worker, with no API and no network.
- `cmd/ntbrainbox-ds4-worker`: the driver as a worker program.
- The engine library and a model are not part of this module. A turn with a real model is
  an opt-in test. It has been run unconfined on macOS (Metal), and in a box on Linux with
  an NVIDIA GPU only.
- Does not build for Windows, because `ds4go` does not.

### `ntbrainbox` (AGPL-3.0-only with the Linking Exception, or commercial)

Needs Go 1.26 and `ntconfine` v0.4.0.

- **`Confined`**: a launcher that starts a worker program in the OS sandbox through
  `ntconfine`, with its frame stream on file descriptor 3, a workspace (`BoxOptions`), a
  private scratch directory, and no network unless given a proxy socket. It never runs a
  worker unconfined: where the sandbox is unavailable, the launch fails.
- **`ServeProxy`**: the host end of a boxed worker's only way out, a Unix socket that
  forwards to named upstreams and adds credentials on the host side, so a key never
  enters the box.
- **`BoxOptions.GPU`** lets a boxed worker compute on the GPU. `BoxOptions.Signals` and
  `Metadata` let tools stop the processes they start and change file modes where the
  machine can keep that inside the box; `BoxCapabilities` reports what it can.
- **`CheckCommercialLicense`** and its relatives, re-exported from `ntconfine`. Nothing
  refuses to run without a key.

Known and not closed:

- **The proxy box is not verified on Linux.** It needs a 7.1 kernel, and this module's
  tests of it have run on macOS only. A box with no network is verified on both.
- **On Linux a deployment must ship `ntconfine-stage`** beside the host program, or set
  `BoxOptions.StagePath`. It must be built without cgo.
- **The GPU grant exposes the GPU driver's attack surface** and the machine's GPU time and
  memory, which nothing here limits (`DECISIONS.md` B14).
- **Not built**: the split-box tool runner, a loopback relay for harnesses that need
  `HTTPS_PROXY`, and a pseudo-terminal allowance. The Claude Code driver runs unconfined
  only.
- **The license texts have not had legal review** as texts for this module.

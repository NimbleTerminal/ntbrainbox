# Decisions

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
-->

Deliberate design decisions, and where the build departs from the project specification
(the `ntbrainbox` spec of 2026-11-15). The rule for anything the spec leaves open: pick the
option that gives the agent less access by default. Evidence for how the Claude Code CLI
behaves is in `pkg/brainbox/drivers/claude/NOTES.md`.

Evan's decisions of 2026-11-15, which the rest follows from:

1. ntbrainbox owns the session and its events. ntbridles depends on it.
2. An unconfined mode is available, for those who run without the confinement layer.
3. `ntconfine` will gain network and pseudo-terminal allowances for agent workloads.

---

## B1. What is built and what is not

Everything built so far is in the MIT sub-module `pkg/brainbox` (B2). Paths below are
relative to it.

| Spec item | State |
|---|---|
| fd 3 frame protocol, codec | **Done**: package `wire` (spec: `protocol.go`) |
| Session lifecycle: start, prompt, cancel, close | **Done**: `box.go` |
| Host tool registry with schema inference | **Done**: `tools.go` |
| Approval handler and observer hooks | **Done**: `hooks.go` |
| Worker-side framework for drivers | **Done**: package `worker` (not in the spec; see B4) |
| A reference driver | **Done**: `drivers/claude`, direct topology only (spec asked for `drivers/antigravity`; see B7) |
| Unconfined launcher | **Done**: `Direct` |
| `ntconfine` policy builder (`policy.go`) | **Not started**; belongs in the root module |
| Confined launcher (worker process on fd 3) | **Not started**; root module |
| `cmd/ntbrainbox-runner` (split-box tool runner) | **Not started**; root module |
| `ntconfine` network modes and pty allowance | **Not started**; changes belong in `ntconfine` |
| `drivers/antigravity` | **Not started** |

Everything marked done is exercised by tests under `-race`. The Claude Code driver is also
checked against the real CLI by an opt-in test (`task live`).

## B2. Two modules, two licenses

**Decision** (Evan, 2026-11-15): mirror `ntconfine` and `ntmediabox`.

| Module | License | Holds |
|---|---|---|
| `nimbleterminal.dev/ntbrainbox` (repository root) | `AGPL-3.0-only` with the NimbleTerminal Open-Source Linking Exception, or a Neomantra commercial license | Confinement: the `ntconfine` policy builder, the confined launcher, the sandboxed tool runner. **Nothing is built here yet.** |
| `nimbleterminal.dev/ntbrainbox/pkg/brainbox` | MIT | The protocol (`wire`), the session, host tools, the worker framework, the drivers, and the unconfined `Direct` launcher |

- **Where the line is, and why.** Confinement is the licensed part. Everything needed to run
  an agent without it is MIT. That follows from two things Evan said: an unconfined mode
  must be usable without a license, and anyone adapting a harness needs a published
  interface. So the session and the drivers are on the MIT side, not only the wire types.
- **This is the same line `ntmediabox` draws.** `pkg/mediabox` (MIT) holds the protocol, the
  host-side `Client`, the worker-side `Serve` and the `Decoder` interface; the root holds
  `StartMediaHelper`, which launches the worker inside `ntconfine`. Here `Session` is the
  client, `worker.Serve` and `worker.Driver` are the server side, and the confined launcher
  is what the root will hold.
- **Drivers stay inside `pkg/brainbox`** (Evan, 2026-11-15). The media decoders live in their
  own repositories because media is a much larger surface; agent drivers are few and small.
  A driver that needs heavy dependencies can still become its own module later.
- When the confined launcher exists it should fail closed like `ntconfine` (which refuses to
  run unsandboxed unless `Policy.AllowUnsandboxed` is set). `Direct` is the deliberate,
  explicitly named way to run without a sandbox.
- The MIT module never imports the root module, `ntconfine` or `ntmediabox`.
  `TestMITModuleImportsNoAGPLModule` enforces it, along with the MIT header on every file.
- The MIT module has one dependency, `github.com/google/jsonschema-go` (MIT), for host tool
  argument schemas. `pkg/confine` and `pkg/mediabox` have none.
- Root files carry
  `SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial`;
  files under `pkg/brainbox` carry `SPDX-License-Identifier: MIT`. `TestSPDXHeaders` checks both.
- `LICENSE` and `LICENSE-COMMERCIAL.md` are `ntmediabox`'s texts with the module name changed
  and the lists of example MIT modules replaced by `ntbridles`. `pkg/brainbox/LICENSE` is the
  neighbors' MIT text. **None has had legal review as a text for this module.**
- `go.work` joins the two modules. Tasks run with `GOWORK=off` and visit each module.
- **Release order**, when the time comes, as in `ntmediabox`: tag `pkg/brainbox/vX.Y.Z` first,
  then point the root `go.mod` at it, then tag the root.
- **Not done**: the `CheckCommercialLicense` honor-gate. The neighbors' version lives in
  `ntconfine`'s root module, so it arrives with the confined launcher, in the root module.
- The repository stays private and untagged until Evan decides.

## B3. NDJSON, not Protobuf

- **Decision**: a frame is one JSON object on one line, with `"type"` first.
- **Why**: the spec allows either. NDJSON lets a worker be written in any language with
  nothing but a JSON library, which matters for Python and Node harness sidecars; a frame can
  be read in a log; and it needs no code generation step.
- Frames are capped at 64 MiB by default. An oversized or unreadable line becomes
  `wire.Unknown`; it never stalls or corrupts the stream.

## B4. Frames and concepts added to the spec

- `status`: a content-free progress hint (requesting, thinking) for a status line.
- `approval_cancel`: the worker withdraws an approval request, for example when its turn is
  cancelled. Without it a dialog would stay open for a call that will never run.
- `error`: a problem that is not the outcome of a turn. In place of `ready` it says why the
  worker could not start. Kinds are a closed list (`not_installed`, `not_authenticated`,
  `session_not_found`, `tools_unavailable`, ...).
- `Init.Resume` and `Ready.Session`: continue a conversation in a new worker. This is local
  to one machine and one working directory; it is not session migration.
- `Ready.Capabilities`: `resume`, `thoughts`, `structured_output`, `attachments`, `usage`. A
  driver lists only what it implements; a prompt using an unlisted feature fails cleanly.
- `Topology` has a third value, `direct`, for the unconfined mode.
- `ToolSpec.ReadOnly`: read-only host tools run without approval; every other host tool
  needs approval per call. The spec left the approval policy unspecified.
- `tool` frames are sent for host-bridged tools too (with `host: true`), so a UI renders all
  tool activity from one frame type. The spec's `ToolLifecycleEvent` covered only in-sandbox
  tools.
- Package `worker`: `Serve` owns framing, turn bookkeeping, cancellation and correlation, so
  a driver is three methods (`Start`, `Prompt`, `Close`). The same driver runs in-process or
  as the main loop of a worker binary on fd 3.

Compatibility rule: readers ignore unknown properties and unknown frame types; a frame may
only gain optional properties; anything else is a new `ProtocolVersion`.

## B5. One turn at a time

- A `prompt` sent while a turn is running completes at once with error kind `busy`. Queuing
  is the host's business.
- `cancel` names a turn id and does nothing if that turn is not the one running.
- Every turn ends with exactly one `turn_complete`, including a cancelled turn, a turn whose
  driver panicked, and a turn whose harness died.

## B6. "Allow for this session" is remembered by the host

- `Session.Decide` with `allow_session` records the tool name in the host process. Later
  requests for that tool are answered there and never reach the UI.
- Nothing is written to the harness's own settings. Approving something in one session never
  changes what the harness does outside it.
- A denial is not remembered: the next call asks again.

## B7. The first driver is Claude Code, not Antigravity

- The spec names `drivers/antigravity` as the reference adapter. The Claude Code protocol
  had already been recorded, parsed and fuzzed (in ntbridles, before this repository existed),
  so it became the first driver and the proof that the frames fit a real harness.
- **Limit**: the frames have been validated against one harness. Expect them to move when
  the second driver is written, and let them move then, against a real protocol.

## B8. The Claude Code driver

- Uses the user's own installed `claude` and its existing login. It never reads, stores or
  forwards credentials. The login check reads one boolean from `claude auth status` and
  discards the rest, which includes the account's email.
- **Default access is nothing**: `--tools ""`, `--strict-mcp-config`, `--setting-sources ""`,
  `--disable-slash-commands`. The agent has only host-bridged tools, and the user's own MCP
  servers, hooks, plugins and skills are not loaded. `Options["builtin_tools"]` opts in to
  the CLI's own tools by name. Never `--bare` (it disables the subscription login) and never
  a permission bypass. `TestLaunchArguments` pins the exact arguments.
- **Host tools travel over the control channel** as MCP messages (`type: "sdk"` servers).
  Nothing listens on a port or socket and there is no token.
- **Approvals travel over the control channel** (`--permission-prompt-tool stdio`), the route
  the official SDKs use. The CLI can withdraw a request, which becomes `approval_cancel`.
- **Tool names**: host tool `chart.zoom` is tool `zoom` on server `chart`, which the CLI
  calls `mcp__chart__zoom`. A one-part name goes on server `host`. Frames always carry the
  host's name. `MaxToolNameLen` (48) guarantees the mapped name fits the CLI's 64 characters.
- **Lifecycle**: new sessions start with `--session-id`, resumed ones with `--resume`. Cancel
  is the `interrupt` control request and the process survives it. Close is: close stdin,
  wait, SIGTERM the process group, wait, SIGKILL the group. A CLI that ignores all of that
  is killed (`TestStubbornCLIIsKilled`).
- **Text is delivered once.** The CLI sends text both as deltas and as a whole message; the
  driver forwards the deltas and drops the duplicate.
- **Not implemented**: attachments and structured output (not advertised, and refused if
  requested), and any topology but `direct`.
- **Not yet observed** in a recording: the CLI withdrawing a permission request. The handling
  is written from the SDK source.

## B9. Constraints the confinement work must respect

Recorded now so the next phase does not rediscover them:

- `ntconfine` today denies all network (including Unix sockets) and the terminal, and its
  `Policy` has only read, write and exec path lists plus rlimits. The spec's network modes
  and pty allowance are perimeter changes to a library whose promise is that workers cannot
  open sockets. They need their own review in `ntconfine`.
- Split-box with an offline runner appears to fit `ntconfine` as it is. Not yet tested.
- A full-box worker with a scratch home cannot use a subscription login, and a
  credential-injecting proxy must not be used for one (`pkg/brainbox/drivers/claude/NOTES.md` 2.5).

## B11. Metering, budgets and the audit log

All three live in the session (`pkg/brainbox`), so they work the same for every driver and
every launcher.

- **`Session.Stats`**: turns and how they ended, tokens, cost, tool calls by name, host tool
  calls, and approvals asked, allowed, denied, auto-allowed and withdrawn.
  - Tool calls, approvals and timings are counted by the host from what it saw.
  - **Tokens and cost are what the worker reported about itself.** For an untrusted worker
    that is a claim. A figure the host can stand behind needs the host to see the model
    traffic, which is what the host-owned proxy of the full-box topology would provide.
- **`Config.Budget`**, enforced by the host:
  - `MaxCostUSD` and `MaxTurns` are checked before each prompt; `Prompt` returns
    `ErrBudgetExceeded`.
  - `MaxToolCallsPerTurn` and `MaxTurnTime` cancel a running turn.
  - A `BudgetExceeded` event says which limit was hit. When it cancelled a turn it arrives
    just before that turn's `turn_complete`.
  - The cost cap is also sent to the worker (`Init.MaxCostUSD`) so a harness that can stop
    mid-turn does. The Claude Code driver passes it as `--max-budget-usd`.
  - **A cost cap overshoots.** Cost is known only when a model request finishes, in the host
    and in the CLI alike. Budget for the cap plus one turn.
- **`AuditLog`**, an `Observer` that writes JSON lines:
  - Records what the agent was given, each prompt, every tool call with its arguments,
    every approval and decision, each turn's outcome and cost, budget events and the exit.
  - **By default it records what was done, not what was said**: sizes of prompts, replies
    and tool results, not their text. `AuditOptions.Content` adds the text. The system
    prompt and streaming deltas are never recorded.
  - Tool arguments are always recorded and are not redacted. They can hold user data.
  - Each record carries a sequence number and the hash of the record before it.
    `VerifyAuditLog` detects an edited, removed or reordered record. It cannot detect a
    cut-off tail or a changed last record by itself; comparing against a separately stored
    `AuditLog.Head` does.
  - A log that cannot be written does not stop the session. Check `AuditLog.Err`.
- **Not done**: exporting metrics to a metrics system (the `Stats` struct is the whole
  interface), per-tool or per-day budgets, redaction rules, and log rotation.

## B10. Layout differences from the spec

- The spec's single package is two modules (B2). `box.go`, `tools.go` and `hooks.go` are in
  `pkg/brainbox`; `policy.go` and `cmd/ntbrainbox-runner` will be in the root.
- `protocol.go` is package `pkg/brainbox/wire`, so a Go worker can import the frames without
  the host session.
- `pkg/brainbox/drivers/claude/` replaces `drivers/antigravity/` for now (B7).
- `pkg/brainbox/worker/` is new (B4).

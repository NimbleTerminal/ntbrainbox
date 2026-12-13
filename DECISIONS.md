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

1. ntbrainbox owns the session and its events. ntbridle depends on it.
2. An unconfined mode is available, for those who run without the confinement layer.
3. `ntconfine` will gain network and pseudo-terminal allowances for agent workloads.

---

## B1. What is built and what is not

Unless a row says "root module", paths are relative to the MIT sub-module `pkg/brainbox` (B2).

| Spec item | State |
|---|---|
| fd 3 frame protocol, codec | **Done**: package `wire` (spec: `protocol.go`) |
| Session lifecycle: start, prompt, cancel, close | **Done**: `box.go` |
| Host tool registry with schema inference | **Done**: `tools.go` |
| Approval handler and observer hooks | **Done**: `hooks.go` |
| Worker-side framework for drivers | **Done**: package `worker` (not in the spec; see B4) |
| Drivers | **Done**: `drivers/claude` (the Claude Code CLI), `drivers/fantasy` (an in-process agent on Charm's Fantasy library) and `drivers/ds4` (the ds4 local inference engine through ds4go; B13). The spec asked for `drivers/antigravity`; see B7 |
| Access grants, granted MCP servers, per-turn tool narrowing | **Done**: `wire`, `box.go` (B12) |
| Totals, budgets, audit log | **Done**: `meter.go`, `audit.go` (B11) |
| Unconfined launcher | **Done**: `Direct` |
| `ntconfine` policy builder | **Done, basic**: root module `policy.go` (`BoxOptions`): workspace, read-only workspace, scratch home, extra read and exec paths, proxy socket, limits. No toolchain presets yet |
| Confined launcher (worker process on fd 3) | **Done**: root module `Confined`. Verified against the real sandbox on macOS, and on Linux (7.0 kernel, aarch64, in Docker: `task test-linux`) for a box with no network. A box with a proxy socket is verified on macOS only: on Linux it needs a 7.1 kernel and has not been run on one (B9) |
| Host proxy with credential injection (`NetworkHostProxy`) | **Done**: root module `ServeProxy` |
| A boxed agent | **Done**: `drivers/fantasy/cmd/ntbrainbox-fantasy-worker`, run end to end in the macOS sandbox against a fake model API behind the proxy |
| `cmd/ntbrainbox-runner` (split-box tool runner) | **Not started**; root module |
| Loopback-TCP relay for harnesses that need `HTTPS_PROXY` | **Not started** (B9) |
| `ntconfine` proxy socket | **Done**, released in `ntconfine` v0.4.0; verified there on Linux 7.1 and 7.3.4 kernels (B9) |
| GPU in a box | **Done on macOS and on Linux with the NVIDIA driver**: `BoxOptions.GPU`, on `ntconfine` v0.4.0's `Policy.GPU` (B14). Run with a real model on Linux only |
| `ntconfine` pty allowance | **Not started** |
| `drivers/antigravity` | **Not started** |

Everything marked done is exercised by tests under `-race` (the root module's run without
it on Linux, where the test binary is also the sandbox stage and `ntconfine` refuses a
stage linked with cgo). The Claude Code driver is also
checked against the real CLI by an opt-in test (`task live`).

## B2. Four modules, two licenses

**Decision** (Evan, 2026-11-15): mirror `ntconfine` and `ntmediabox`.

| Module | License | Holds |
|---|---|---|
| `nimbleterminal.dev/ntbrainbox` (repository root) | `AGPL-3.0-only` with the NimbleTerminal Open-Source Linking Exception, or a Neomantra commercial license | Confinement: the `ntconfine` policy builder (`BoxOptions`), the confined launcher (`Confined`) and the host proxy (`ServeProxy`). The sandboxed tool runner is not started |
| `nimbleterminal.dev/ntbrainbox/pkg/brainbox` | MIT | The protocol (`wire`), the session, host tools, the worker framework, the Claude Code driver, and the unconfined `Direct` and `DirectFunc` launchers |
| `nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/fantasy` | MIT | The Fantasy driver and its worker program. Its own module because of what Fantasy depends on; needs Go 1.27.4 |
| `nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/ds4` | MIT | The ds4 driver and its worker program (B13). Its own module because of ds4go; needs Go 1.26.2 |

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
  and the lists of example MIT modules replaced by `ntbridle`. `pkg/brainbox/LICENSE` is the
  neighbors' MIT text. **None has had legal review as a text for this module.**
- Each module carries a `THIRD_PARTY_NOTICES.md` generated from what it links
  (`task notices`); `task check` fails when one is out of date.
- **`go.work` is committed and joins the four modules**, as in `ntconfine` and `ntmediabox`.
  It is for editing and for `task test-workspace`, which tests the modules against each
  other as they are in the tree. Every other task runs with `GOWORK=off` and visits each
  module, so each is built as a program importing it would build it. `go.work`'s `go` line
  is the highest of the four modules' (1.27.4, from the Fantasy driver); each module's own
  `go` line is the lowest its dependencies allow, so they differ on purpose.
- **Release order.** The other three modules require `pkg/brainbox`, so it is tagged first
  and they are tagged from a later commit. All four take the same version number. Evan
  tags and pushes; no task does.
  1. `task release-ready`. Tag that commit `pkg/brainbox/vX.Y.Z` and push the tag.
  2. `task release-pin VERSION=vX.Y.Z`: the root module and the two drivers require
     `pkg/brainbox vX.Y.Z` and lose their `replace` directives. `task check`, then commit.
  3. Tag that commit `pkg/brainbox/drivers/fantasy/vX.Y.Z`, `pkg/brainbox/drivers/ds4/vX.Y.Z`
     and `vX.Y.Z`, and push them.
  4. `task release-verify VERSION=vX.Y.Z` builds a new module that requires all four.
  - Until the first release the three modules reach `pkg/brainbox` through a `replace`,
    which only works inside this repository. After it, they require the last tagged
    `pkg/brainbox`: a change that spans modules is developed through `go.work`, and
    released by tagging `pkg/brainbox` and pinning again.
- **The root module imports `ntconfine`**, which is under the same dual license, at v0.4.0:
  the first release with `Policy.ProxySocket`, `GPU`, `AllowSignals` and `AllowMetadata`.
  The MIT modules build without it.
- **The commercial license key**: the root module re-exports `ntconfine`'s
  `CheckCommercialLicense` and its relatives, as `ntmediabox` does, with `LicenseModule`
  as this module's name in a key's scope. `Confined` does not call it and nothing refuses
  to run without a key: running under the AGPL needs none, and neither neighbor gates on it.
- The repository is untagged until Evan tags it.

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
- **The session enforces that approval; the worker only asks for it.** A worker in a box
  is the host's own program but can be subverted by what the agent reads, so its gate
  (`worker.ToolGate`, or the harness's own permission prompt) is not the control. The
  session records each allow it gives for a host tool (`hostgate.go`) and runs a call to a
  tool that is not read-only only against one of them:
  - The tool must match, and the arguments must be the same JSON value as was approved
    (key order and spacing do not matter). What runs is the approved text, not the
    request's.
  - An approval covers one call and lapses when its turn ends. "Allow for this session"
    still answers later requests without asking anyone, but the worker must still send each
    request.
  - Read-only is what the host's registry says, not what the worker says.
  - A refused call fails for the model with a message, and is counted in
    `Stats.HostToolsRefused`. A well-behaved worker never causes one.
  - `ToolGrant` already worked this way: it asks and runs in the host.
- `tool` frames are sent for host-bridged tools too (with `host: true`), so a UI renders all
  tool activity from one frame type. The spec's `ToolLifecycleEvent` covered only in-sandbox
  tools.
- Image results from host tools: `HostToolResponse` gained an optional `content` property, a
  list of `{text, image{media_type, data}}` blocks (`data` is base64, as encoding/json writes
  `[]byte`), used in place of `result`. It is an optional property, so `ProtocolVersion` is
  unchanged: a host that never sends it is unaffected, and a worker that predates it sees an
  empty result. A `ToolHandler` returns `Image`, `*Image`, `Content` or `[]Content` (aliases
  of `wire.Image` and `wire.Content`) to use it; any other value is JSON as before.
  `HostTools.Call` stays JSON-only and flattens content to text with an
  `[image omitted: image/png, N bytes]` placeholder per image; `HostTools.CallContent` keeps
  the images. `worker.Host` gained `CallToolContent`; a driver that cannot show images keeps
  using `CallTool` (and `ToolGate`) and gets that flattened text, so `drivers/fantasy` and
  `drivers/ds4` needed no change. The audit log records an image as its placeholder and its
  size in `result_bytes`, never its data.
- `HostToolRequest.ToolCall` and `brainbox.CallFrom(ctx)`: carries the model's call id (`Tool.ID` / `ApprovalRequest.ToolCall`, including `_meta["claudecode/toolUseId"]` on Claude Code's MCP `tools/call`) through to `ToolHandler`s in both `Session` and `ToolGrant`, so a host governor can bind pre-approval vetted plans and tickets to the exact invocation without canonicalizing JSON arguments.
- `ApprovalDecision.Basis` and `ApprovalDecision.Subject`: optional decision provenance (`human`, `trust`, `allowlist`, `policy`) and the resolved summary shown or logged, recorded in `AuditLog` and counted under `Stats.ApprovalsAuto` when `trust` or `allowlist` allowed a call.
- `worker.ToolGate.CallContent` and `drivers/fantasy` media/attachments: `ToolGate.CallContent` keeps `[]wire.Content` blocks for the driver while emitting flattened text on `wire.Tool`. `drivers/fantasy` supports `Prompt.Attachments` (`CapAttachments`, preserved in multi-turn history) and opt-in `Options.ToolImages` (off by default because Fantasy's `google` provider currently drops media tool results, while `anthropic` and `openaicompat` transmit them).
- `ServeProxy` query, header and path hardening: strips worker-supplied `X-Goog-Api-Key`, `X-Goog-User-Project`, `Anthropic-Beta`, and credential/beta URL query parameters (`key`, `api_key`, `apikey`, `access_token`, `token`, `beta`), and enforces optional `Upstream.AllowedPaths` exact/prefix matching.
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

## B7. Two drivers of opposite shapes; Antigravity not yet

- The spec names `drivers/antigravity` as the reference adapter. The Claude Code protocol
  had already been recorded, parsed and fuzzed, so it became the first driver.
- **`drivers/fantasy` is the second**, chosen because it is the opposite shape: no
  subprocess and no protocol to parse. Fantasy's agent loop runs in the worker against a
  model the application supplies, and it has no tools of its own.
- **What the second driver changed in the protocol: nothing had to be removed, and three
  things turned out to be optional.** Resume, cost in dollars, and tools of the harness's own
  are things Claude Code has and Fantasy lacks. All three were already optional
  (`CapResume`, a zero `CostUSD`, an empty `Ready.Access`). Per-turn tool narrowing went the
  other way: Fantasy does it, Claude Code cannot, and it is a capability.
- The Fantasy driver:
  - Takes a `fantasy.LanguageModel` from the application. Choosing the provider, and
    supplying any API key, happens there. The driver never sees a key.
  - Offers the model only host-bridged tools. A tool that is not read-only asks for approval
    inside the tool call, so a refusal reaches the model as that call's result.
  - Model APIs do not allow a dot in a tool name, so `chart.zoom` is offered as
    `chart__zoom`. Frames carry the host's name.
  - Keeps the conversation in memory. A cancelled or failed turn leaves it unchanged. It
    cannot resume and says so.
  - Stops a turn after `MaxSteps` model requests (32 by default).
  - **Is tested only against a scripted model.** No test calls a real provider, because
    none was available to test with. The Fantasy calls it makes are the library's
    documented streaming loop; how a particular provider behaves under it is unverified.
- It is **its own module**, `pkg/brainbox/drivers/fantasy`, still inside `pkg/brainbox` as
  agreed. Fantasy's module requires every provider's SDK; as a package of `pkg/brainbox` it
  would put all of that in the module graph of a session that uses another driver.
- It builds against upstream `charm.land/fantasy v0.45.2`, which needs Go 1.27, and against
  nothing else. (Evan, 2026-11-15: the neomantra Fantasy fork is not maintained; use
  upstream.) Any upstream provider works by passing its model in.

## B13. Drivers for local engines; ds4go is the first

**Decision** (Evan, 2026-11-15): a driver for ds4go, with more LLM engines expected.

- **Three kinds of driver exist now**, and a new one is one of them:
  1. *An agent program that somebody else wrote* (`drivers/claude`): launch it, speak its
     protocol, translate.
  2. *A library that supplies an agent loop over model APIs* (`drivers/fantasy`).
  3. *A local inference engine with its own loop* (`drivers/ds4`): the model runs in the
     worker's process, with no API, key or network.
- **`worker.ToolGate` is what kinds 2 and 3 share.** A driver registers each host tool with
  its engine as a function that calls the gate. The gate reports the call, asks for
  approval when the tool is not read-only, runs it in the host, and hands the outcome back
  as text for the model, a refusal or failure included. Approval behaves identically
  whichever engine is underneath, because no driver implements it. `worker.ModelToolNames`
  does the name mapping models need (`chart.zoom` becomes `chart__zoom`).
- **Adding an engine** is then: open a session on it, register the tools through the gate,
  translate its text and reasoning stream into frames, keep the conversation, refuse what it
  cannot do. `drivers/ds4/driver.go` is about 250 lines and is the model to copy.
- **The ds4 driver**:
  - Uses ds4go's own tool loop, which knows each model family's prompt and tool-call syntax,
    rather than a loop of ours.
  - Takes an already-open `Engine` from the application and never closes it. Loading a model
    is slow and takes tens of gigabytes, so one engine serves many sessions; the driver owns
    only its session.
  - ds4go ends its loop when a tool returns an error. A refused or failed host tool is
    therefore returned to the model as text beginning `Error:`, so the model can react and
    the turn continues. Only cancellation and a lost host stop the loop.
  - A call to a tool that was not offered this turn fails the turn (ds4go refuses it).
  - Reports no token usage, cannot resume, has no tools of its own, supports per-turn tool
    narrowing.
  - Its own module (`pkg/brainbox/drivers/ds4`), like the Fantasy driver, to keep ds4go's
    dependencies out of other sessions.
- **Verified on ds4go's mock engine only.** The tests run ds4go's real tool loop with
  scripted model output. **No real model has been run through the driver**: live streaming
  events, real tool-call syntax and sampling are untested. The machine this was written on
  has the engine and models installed and idle; a load is an 80 GiB commitment and the right
  engine options were not something to guess at.
- **In a box**: a local model needs no network, which suits the offline box, and it needs the
  GPU, which a box can now grant (B14). Not yet tried with ds4 itself.

## B14. GPU in a box

**Request** (Evan, 2026-11-15): work out how to allow the GPU securely.

- **`BoxOptions.GPU`** grants a boxed worker the GPU, off by default. It maps to
  `ntconfine`'s `Policy.GPU`, released in v0.4.0.
- **What it takes on Apple silicon**, found by experiment (run a Metal compute pass in the
  sandbox, add allowances until it works, remove every one that can be removed):
  1. Opening one IOKit user client, the GPU device.
  2. Looking up one Mach service, the system shader compiler. Needed only when shaders are
     compiled at run time, which is what the installed `libds4` does (it calls Metal's
     compile-from-source entry point and ships no precompiled shader library).
  3. A readable working directory. A process that touches Metal reads its working
     directory at start-up and dies silently if it cannot. `Confined` now always starts the
     worker in its scratch directory.
- **Verified**: `ntconfine`'s `TestDarwinGPU` runs a compute pass with a shader compiled from
  source inside the sandbox, and shows other system services, `/etc` and TCP are still
  refused with the GPU granted. Here, `TestConfinedWorkerIsBoxed` checks the worker starts
  in its scratch directory.
- **What it exposes**: the GPU driver, which is kernel code the worker can now call
  directly; the shader compiler service; and the machine's GPU time and memory, which
  nothing here limits. It does not expose the display, other devices, other services, or
  the network. The reasoning is in `ntconfine/SECURITY.md` section 6.
- **Linux with the NVIDIA driver works, with a real model** (2026-11-15, on `dwarfspark`:
  Linux 7.0 aarch64, NVIDIA GB10, Landlock ABI 8). `TestLiveConfinedDS4` loads the 87 GB
  ds4 model in the box and runs a turn with a read-only tool call, an approved tool call
  and a final answer: 25 s to load and 39 s for the turn, the same as unconfined.
  - What `ntconfine` grants for it is listed in its `SECURITY.md` section 6: the driver's
    device nodes, some of `/proc` and `/sys`, two files of the worker's own in `/proc`,
    truncation, and one kind of socket.
  - **The socket is the part to weigh** (reviewed and tightened 2026-11-15; Evan chose to
    try refusing the socket calls rather than refuse the GPU on older kernels).
    - CUDA makes two Unix sequenced-packet sockets while starting. It tries to connect one
      to NVIDIA's optional sharing daemon and carries on when that fails. It binds the
      other to an abstract name of its own and listens on it, and fails if it cannot.
    - So `ntconfine` now refuses `connect` under a GPU policy with no proxy socket: the
      worker can connect out to nothing, on any kernel. Before this, on kernels older than
      7.1, it could reach any such socket with a path.
    - `bind` and `listen` have to stay. **A process outside the box can therefore connect
      to a socket the boxed worker listens on.** That is not closed and cannot be with
      the mechanisms in use. `ntconfine/SECURITY.md` section 6 says what follows from it.
    - `TestLiveConfinedDS4` passes with this in place (25 s to load, 38 s for the turn).
  - What the host has to supply, beyond `GPU: true`: read access to the CUDA library
    directory, `/etc/ld.so.cache`, `/usr/share/nvidia`, `libds4`'s directory and the
    model; `WritePaths: ["/tmp/ds4.lock"]`, a lock `libds4` keeps at a fixed path; and the
    worker flag `-no-run-lock`, because ds4go otherwise needs a lock file beside the
    model, which the box has read-only. With that flag the host must make sure only one
    process loads the model.
  - **`BoxOptions.WritePaths`** was added for that lock file.
- **Not verified**:
  - **ds4 in the box on macOS.** Only a small Metal compute pass has run there. ds4's Metal
    backend does not start on this Mac at all, boxed or not, with either `libds4` build
    tried (its shaders fail to compile on macOS 27.2), so that is ds4's to fix first.
  - **Linux with other GPUs or on x86-64**, and other CUDA runtimes.
  - **Intel Macs**, which have different GPU device classes.
- **Shaders are recompiled each time a worker starts**, because the box cannot write Metal's
  shader cache. That is once per process, not once per use, and for an engine opened once
  and shared by many sessions it is once per engine load. Evan's expectation (2026-11-15) is
  that this is not a large cost, and next to loading a model it should not be. It is
  inferred from Metal's warning about its cache directory, not measured. If it ever matters,
  try giving the box a writable cache directory of its own.

## B8. The Claude Code driver

- Uses the user's own installed `claude` and its existing login. It never reads, stores or
  forwards credentials. The login check reads one boolean from `claude auth status` and
  discards the rest, which includes the account's email.
- **The login check runs before every start and no session process is launched for a
  logged-out user.** It is a run of the CLI, which hosts measured at a second or more.
  `Options.SkipAuthCheck` drops it for a host that restarts sessions often; the first turn
  then reports a logged-out user with the error kind `not_authenticated`. The version is
  asked for while the CLI starts, since it is only reported.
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
- **Host tool images** go to the CLI as MCP `{"type":"image","data":<base64>,"mimeType":...}`
  content blocks after the text block (`TestServeMCP`). Observed on 2026-11-15 (Claude Code
  2.1.325, haiku): the session transcript showed the tool result with a base64 `image/png` block,
  and the model described the scene correctly. The `tool` frame's `Result` for the call carries
  only the text blocks.
- **Not implemented**: attachments and structured output (not advertised, and refused if
  requested), and any topology but `direct`.
- **Not yet observed** in a recording: the CLI withdrawing a permission request. The handling
  is written from the SDK source.

## B9. Confinement: what `ntconfine` can do now, and what it cannot

**Decision** (Evan, 2026-11-15): `ntconfine` should permit network access, highly controlled.

What was built in `ntconfine` (released in v0.4.0):

- **`Policy.ProxySocket`**: one Unix stream socket, owned and served by the host, is the
  worker's only way out. Everything else about the network stays denied. An allowlist and
  any API key live in the host process behind that socket; the worker never holds a key.
- This is the spec's `NetworkHostProxy` mode. `NetworkOffline` is `ntconfine`'s default and
  needs nothing.
- Verified on macOS against the real sandbox. On a real Linux 7.0 kernel the policy is
  refused as designed. **The Landlock rule that pins the socket has now run** (2026-11-15):
  `ntconfine`'s tests pass on Linux 7.1.0 (Landlock ABI 9) and 7.3.4 (ABI 10), aarch64, in
  a KVM guest. Not run on x86-64.
- A review of the branches the same day found two gaps, both now closed in `ntconfine`:
  a worker with a proxy socket could listen on an abstract socket name, and on kernels
  older than 7.1 any worker could send datagrams to a socket by path through a datagram
  socket pair. A boxed worker now cannot name a socket, listen, or create a datagram pair
  (the GPU is the one exception, see B14).
- **Running `ntconfine` on Linux found a bug that hid on macOS**: every open with `O_TRUNC`
  was refused, so an agent could not overwrite a file. `Policy.AllowTruncate` fixes it and
  `Confined` sets it.
- **Running ordinary tools in the box on Linux found two more** (2026-11-15): 31 of 44
  everyday commands failed, because `kill` and every change of a file's mode or timestamps
  were refused. That took out `git init`, a compiler's linker, `touch`, `cp -p`, `tar`,
  Python's file copying, `timeout`, and stopping a subprocess. `ntconfine` now has
  `Policy.AllowSignals` and `Policy.AllowMetadata` for them (its `SECURITY.md`, sections 7
  and 8); with both, 43 of the 44 pass, and the last also fails outside any sandbox.
- **`BoxOptions.Signals` and `BoxOptions.Metadata`** (Evan, 2026-11-15: add them, on by
  default where available). Each is a `Feature`: on where the machine can keep it inside
  the box (the default), required, or off.
  - A box still starts where one is unavailable; it is then as tight as before, and tools
    that need the feature fail in it. `BoxCapabilities` tells a program which it will be,
    with a reason it can show its user, before an agent starts.
  - `Signals` needs Linux 6.12. `Metadata` needs an unprivileged user namespace with full
    rights inside it. **Ubuntu withholds that until an AppArmor profile for the stage
    binary is installed as root** (an example is in `ntconfine/packaging/apparmor`), and
    most containers withhold it outright. On stock Ubuntu a boxed agent therefore cannot
    use `git` until that one-time step is done.
  - Verified on Ubuntu 24.04 both ways (`TestBoxLetsToolsWorkWhereItCan`): without a
    profile the box starts, `Metadata` is off and the reason names AppArmor; with one it is
    on. `TestLiveConfinedDS4` passes with the GPU and both features on.
  - On macOS neither changes anything: the sandbox there already confines mode changes to
    what the worker may write, and does not let a boxed worker start a process at all.
    **So a multi-process agent does not run in a box on macOS today.**

What research and experiments established (sources in `ntconfine/SECURITY.md` section 5
and the session that wrote it):

- **Linux can pin one Unix socket path exactly, but only from Linux 7.1** (Landlock ABI 9).
  On older kernels a policy with a proxy socket is refused, not weakened.
- **Linux cannot pin a TCP destination.** Landlock's TCP rules name a port, not an address,
  and seccomp cannot read a socket address. So the spec's `NetworkAllowlist` (egress to
  named hosts) cannot be enforced by the sandbox on Linux; it has to be the proxy's job.
- **A harness that insists on its own TCP connection to an `HTTPS_PROXY`** (Node, Python,
  `git`, `curl`) is not served by a Unix socket alone. macOS can pin a loopback port; Linux
  needs a network namespace with a relay inside it, which is what other agent sandboxes do
  and which depends on unprivileged user namespaces being available. **Not built.**
- **An already-connected socket passed as an inherited descriptor needs no network rule at
  all** and `ntconfine` already supports it (`HelperConfig.ExtraFiles`). For workers this
  repository writes itself (the Fantasy driver, the tool runner) that is the tightest
  option.

What was then built here, in the root module:

- **`Confined(BoxOptions)`**, a launcher that starts a worker under `ntconfine` with its
  frame stream on fd 3. Each launch gets a scratch directory that is the worker's home and
  temporary directory and is removed afterwards; the launcher tells the session these paths
  so the driver and the sandbox cannot disagree. It never runs a worker unconfined: if the
  box cannot be enforced, the launch fails.
- **`ServeProxy(upstreams)`**, the host end of the proxy socket. A worker picks an upstream
  by the host name in its URL; any other name is refused. Configured headers are set on the
  host side and the worker's own `Authorization`, cookie and API-key headers are dropped, so
  a key never enters the box. This is the allowlist: the set of upstream names.
- **Verified on macOS** by `TestConfinedWorkerIsBoxed`, `TestOfflineBox` and
  `TestConfinedFantasyAgentEndToEnd`: a confined worker reads and writes its workspace and
  scratch, cannot read or write outside them, cannot open TCP, reaches only the named
  upstream, and the upstream sees the host's key. The last test runs the real Fantasy worker
  binary and a tool call with approval through the box.
- **On Linux** (2026-12-13, 7.0.14 kernel, aarch64, in Docker with `NT_REQUIRE_SANDBOX=1`:
  `task test-linux`): `TestOfflineBox` and `TestBoxLetsToolsWorkWhereItCan` pass, so a box
  with no network is verified there. `TestConfinedWorkerIsBoxed` and
  `TestConfinedFantasyAgentEndToEnd` need the proxy socket, so a 7.1+ kernel, and are
  skipped: **the proxy box has not been run on Linux.** The test binary doubles as the
  `ntconfine` stage, so on Linux these tests are built without cgo and so without `-race`.
- **On Linux a deployment must ship `ntconfine-stage`** beside the host program, or set
  `BoxOptions.StagePath`. macOS needs nothing extra.

Which driver fits which mode, as a result:

| | Offline | Proxy socket | Needs its own TCP |
|---|---|---|---|
| `drivers/fantasy` (model traffic through a Go HTTP client that can dial a Unix socket) | with a local model | **yes** | no |
| Split-box tool runner | **yes** | not needed | no |
| `drivers/claude` full-box | no | no | yes, and see below |

Constraints that remain:

- A full-box worker with a scratch home cannot use a Claude subscription login, and a
  credential-injecting proxy must not be used for one (`pkg/brainbox/drivers/claude/NOTES.md`
  2.5). Full-box Claude Code is for API-key use, once the TCP relay exists.
- **`ntconfine`'s own threat model puts "running untrusted or adversarial binaries" out of
  scope**: it confines trusted programs that may be subverted by hostile input. An agent
  that can run arbitrary shell commands is closer to an adversarial program. The sandbox
  bounds files and network; it does not make hostile code safe against a kernel bug. The
  approval and budget controls in this repository still matter inside a box.
- The pseudo-terminal allowance in the spec has not been looked at.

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
  - Tool arguments are always recorded, and can hold user data. `AuditOptions.RedactArgs`
    is the host's hook to replace or drop them, by tool name, before the record is
    written and hashed. It covers arguments wherever they appear: tool calls, host tool
    requests, approval requests and a decision's changed arguments.
  - Each record carries a sequence number and the hash of the record before it.
    `VerifyAuditLog` detects an edited, removed or reordered record. It cannot detect a
    cut-off tail or a changed last record by itself; comparing against a separately stored
    `AuditLog.Head` does.
  - A log that cannot be written does not stop the session. Check `AuditLog.Err`.
- **Not done**: exporting metrics to a metrics system (the `Stats` struct is the whole
  interface), per-tool or per-day budgets, redaction of anything but tool arguments (a
  host that sets `AuditOptions.Content` records prompts, replies and results as they are),
  and log rotation.

## B12. Access grants

What the agent may do beyond the host's tools is granted in `init`, by the host, in terms
that mean the same for every harness. The default is nothing.

- **`Access` categories**: `read_files`, `write_files`, `run_commands`, `fetch`,
  `web_search`, `subagents`. Each driver maps a category onto its harness's tools.
  `Ready.Access` reports what was actually enabled, which can be less than what was granted.
- **`MCPServers`**: external MCP servers, by command or URL. A worker that cannot provide one
  refuses to start, because the host asked for a tool the agent would then silently lack.
  Their tools are never pre-approved.
- **`Prompt.OnlyTools`** (`Tools` in the wire frame) narrows the host tools offered for one turn. "None" and "all" are
  distinct on the wire (an empty list against an absent one). A session whose worker lacks
  `tool_selection` returns `ErrUnsupported` rather than run the turn with every tool.
- **Why this is context control as well as access control**: every tool description is sent
  to the model on every request. Granting less means the model reads less and is steered by
  less, as well as being able to do less.
- **In the direct topology, `write_files` and `run_commands` give the agent the user's own
  rights**, limited only by per-call approval. The sandbox is what would bound them.
- Claude Code driver: maps every category except `subagents` (`drivers/claude/NOTES.md`
  1.12), and reports any CLI tool it asked for and did not get. A live test checks the
  mapped names exist in the installed CLI.
- Fantasy driver: has no tools of its own, so enables no category; supports per-turn
  narrowing; refuses external MCP servers.
- **Not done**: skill directories and project instruction files as grants. Both drivers
  currently load neither. A host that wants an instruction file can read it and pass it in
  the system prompt.

## B10. Layout differences from the spec

- The spec's single package is four modules (B2). `box.go`, `tools.go` and `hooks.go` are in
  `pkg/brainbox`; `policy.go` and `cmd/ntbrainbox-runner` will be in the root.
- `protocol.go` is package `pkg/brainbox/wire`, so a Go worker can import the frames without
  the host session.
- `pkg/brainbox/drivers/claude/` replaces `drivers/antigravity/` for now (B7).
- `pkg/brainbox/worker/` is new (B4).

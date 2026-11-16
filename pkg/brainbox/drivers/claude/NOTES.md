# Notes on the Claude Code CLI

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: MIT
-->

Everything in section 1 was observed on **Claude Code 2.1.325** (macOS, arm64, claude.ai login)
on 2026-11-15, by running the CLI. Recorded transcripts are in `testdata/streams/` next to this file; each
claim below names the recording that shows it. Paths, account details and socket names in
the recordings are sanitized.

Recording format: one JSON object per line, `{"dir": "in"|"out"|"meta", "t": seconds, "line": ...}`.
`out` is a line the CLI wrote to stdout, `in` is a line the driver wrote to its stdin, and
`meta` is a driver action (close stdin, send a signal, exit code).

**None of the prompt's three stop conditions apply.** The CLI has a machine-readable
streaming mode in both directions, it can route permission prompts to the host (two ways),
and it runs as a subprocess on the user's existing login (terms: see section 2).

---

## 1. Claude Code's headless interface

### 1.1 The invocation that works

```
claude -p \
  --input-format stream-json --output-format stream-json \
  --verbose --include-partial-messages \
  --tools "" --strict-mcp-config --mcp-config '<json>' \
  --setting-sources "" --disable-slash-commands \
  --permission-prompt-tool <stdio | mcp__server__tool> \
  --model <alias-or-id> [--session-id <uuid> | --resume <uuid>]
```

- `--output-format stream-json` requires `--verbose`. stdout is newline-delimited JSON, one event per line.
- `--input-format stream-json` keeps the process alive across turns. Each user turn is one line on stdin:
  `{"type":"user","message":{"role":"user","content":"..."}}`. `content` may be a string or an
  array of content blocks (`02-multiturn`).
- `--include-partial-messages` adds `stream_event` lines (token deltas). Without it you only get whole `assistant` messages.
- `--replay-user-messages` echoes stdin user messages back on stdout with `"isReplay": true` (`02-multiturn`). Not needed by us.

### 1.2 Event types observed on stdout

Every event carries `type`, `session_id` and `uuid`. Most carry more fields than listed here;
the parser must ignore unknown fields.

| `type` | `subtype` | When | Key fields |
|---|---|---|---|
| `system` | `init` | Start of **every turn** (not once per process) | `session_id`, `cwd`, `model`, `tools[]`, `mcp_servers[{name,status}]`, `permissionMode`, `claude_code_version`, `capabilities[]`, `apiKeySource` |
| `system` | `status` | Before each API request | `status: "requesting"` |
| `system` | `thinking_tokens` | While the model thinks | `estimated_tokens`, `estimated_tokens_delta` |
| `system` | `hook_started`, `hook_response` | Only with `--include-hook-events` | `hook_id`, `hook_name`, `hook_event`, `stdout`, `exit_code`, `outcome` |
| `stream_event` | (see `event.type`) | Only with `--include-partial-messages` | `event` is a raw Messages API stream event: `message_start`, `content_block_start`, `content_block_delta` (`text_delta`, `thinking_delta`, `input_json_delta`, `signature_delta`), `content_block_stop`, `message_delta`, `message_stop`. Also `parent_tool_use_id`, `api_message_id` |
| `assistant` | | One per completed content block group | `message` (Messages API shape; `content[]` of `text`, `thinking`, `tool_use{id,name,input}`), `parent_tool_use_id` |
| `user` | | Tool results, interrupt markers, replays | `message.content[]` of `tool_result{tool_use_id,content,is_error}` or `text`; `isReplay` |
| `rate_limit_event` | | After a request | `rate_limit_info{status,resetsAt,rateLimitType,...}` |
| `result` | `success`, `error_during_execution` | End of every turn | `is_error`, `result` (final text), `num_turns`, `duration_ms`, `total_cost_usd`, `usage`, `modelUsage`, `permission_denials[]`, `terminal_reason`, `stop_reason`, `errors[]` |
| `control_response` | | Reply to our `control_request` | `response{subtype:"success"|"error", request_id, response}` |
| `control_request` | | CLI asks the host something | `request_id`, `request{subtype:"can_use_tool", ...}` |

Things worth knowing:

- A `tools/call` result for an `sdk` MCP server is `{content:[...], isError}`. Content blocks
  are `{type:"text",text}` or, per the MCP spec, `{type:"image",data:<base64>,mimeType}`; the
  driver sends images that way for host tools that return them. The CLI then writes the
  `tool_result` back with the blocks as a list, which `proto.ToolResultContent` reads (text
  blocks only into `Text`; `Raw` keeps the images). Observed 2026-11-15 (2.1.325, haiku): the session transcript
  held the tool result with a base64 `image/png` block, and the model described the scene correctly.
- An `assistant` message is emitted **before** the `content_block_stop` for its block, and a
  `tool_result` can arrive before the `message_delta`/`message_stop` of the message that
  requested it (`03-mcp-permission-allow`, t=2.082–2.088). Ordering between the partial
  stream and whole messages is loose. Key on `tool_use_id`, never on position.
- `result.subtype == "success"` does **not** mean success. A not-logged-in run returns
  `subtype:"success", is_error:true, terminal_reason:"api_error"` (`12-not-authenticated`).
  Use `is_error` and `terminal_reason`.
- `terminal_reason` values seen: `completed`, `aborted_streaming`, `api_error`, and `null`.
- `system/init` lists only connected tools. A bridge that failed to connect shows up as
  `mcp_servers:[{"name":"nt","status":"failed"}]` with `tools: []` and **no other error**
  (`05-mcp-bad-token`). The session must check this on the first init.
- `total_cost_usd` and `usage` are reported per turn, so `TurnDone` can carry them.

### 1.3 Session continuity

- Session ids are UUIDs, reported in every event. `--session-id <uuid>` sets the id for a
  **new** session (`02-multiturn`).
- Transcripts live at `<configDir>/projects/<cwd with every non-alphanumeric char replaced by '-'>/<session-id>.jsonl`.
  `configDir` is `~/.claude` or `$CLAUDE_CONFIG_DIR`. The session is tied to the working directory.
- `--resume <uuid>` continues a session, including one whose process was SIGKILLed mid-turn.
  The model still had the earlier context (`08a-crash-sigkill` then `08b-resume-after-crash`).
- `--session-id <uuid>` for an id that already exists fails immediately:
  `Error: Session ID ... is already in use.`, exit 1, nothing on stdout (`08c-session-id-in-use`).
  **Start with `--session-id`, restart with `--resume`.**
- `--resume` with an unknown id emits a `result` with `is_error:true` and
  `errors:["No conversation found with session ID: ..."]`, exit 1 (`08d-resume-unknown`).
- `--continue` resumes the most recent session in the cwd. We don't use it: it is ambiguous
  when two harnesses share a directory.
- `--fork-session` (with `--resume`) gives the resumed conversation a new id.
- `--no-session-persistence` writes no transcript. Such a session cannot be resumed.

### 1.4 Configuration flags

| Purpose | Flag | Notes |
|---|---|---|
| Built-in tools | `--tools ""` | Removes **all** built-in tools; `init.tools` is then only MCP tools. `--tools "Read,Grep"` opts in by name. This is the lever for "no file or shell tools by default". |
| Pre-approve | `--allowedTools a b` | Listed tools run with no permission prompt (`03`: `chart_visible_range` ran unprompted, `chart_zoom` prompted). |
| Forbid | `--disallowedTools a b` | |
| MCP servers | `--mcp-config <json-or-file>` | Inline JSON works. HTTP form: `{"mcpServers":{"nt":{"type":"http","url":"http://127.0.0.1:PORT/mcp","headers":{"Authorization":"Bearer TOKEN"}}}}`. Tools appear as `mcp__<server>__<tool>`. |
| Only our MCP | `--strict-mcp-config` | Ignores the user's own MCP servers. |
| Ignore user config | `--setting-sources ""` | Skips user, project and local settings (and so the user's hooks and plugins). `--settings <json>` then adds exactly what we want. |
| No skills/commands | `--disable-slash-commands` | |
| System prompt | `--append-system-prompt <text>` | Also `--system-prompt` to replace. Note `--system-prompt-snapshot` defaults to **on**: the prompt is recorded on the first request and reused on resume, even if a later launch passes different text. |
| Permission mode | `--permission-mode <mode>` | Choices in this version: `manual`, `acceptEdits`, `auto`, `plan`, `dontAsk`, `bypassPermissions`. `init` reports the default as `"default"`. |
| Who answers prompts | `--permission-prompts host\|none` | `none` auto-denies anything that would prompt. |
| Route prompts | `--permission-prompt-tool <target>` | **Not listed in `--help`**, but works and is referenced by the `--permission-prompts` help text. See 1.5. |
| Model | `--model <alias\|id>` | `haiku` resolved to `claude-haiku-5-5`. |
| Lockdown | `--restricted` | Removes command/code-running tools and WebFetch, ignores settings files, confines file tools to working dirs, refuses `bypassPermissions`. Useful when a harness opts in to file tools. |
| Spend cap | `--max-budget-usd <n>` | |
| Minimal mode | `--bare` | **Do not use**: it disables OAuth/keychain auth, so a claude.ai login stops working. |

### 1.5 Permission routing: two working routes

**Route A, MCP tool** (`--permission-prompt-tool mcp__nt__permission_prompt`), `03` and `04`:

- The CLI calls the named MCP tool with arguments
  `{"tool_name":"mcp__nt__chart_zoom","input":{...},"tool_use_id":"toolu_..."}`.
- The tool returns one text content block containing JSON:
  allow `{"behavior":"allow","updatedInput":{...}}` or deny `{"behavior":"deny","message":"..."}`.
- On deny, the model sees a `tool_result` with `is_error:true` and the message, and the turn's
  `result.permission_denials[]` lists the call.
- The permission tool is hidden from `init.tools` and from the model.

**Route B, control protocol** (`--permission-prompt-tool stdio`), `07`:

- The CLI writes a `control_request` on stdout:
  ```json
  {"type":"control_request","request_id":"<uuid>","request":{
    "subtype":"can_use_tool","tool_name":"mcp__nt__chart_zoom","display_name":"Chart Zoom",
    "input":{...},"tool_use_id":"toolu_...","mcp_server":{"name":"nt","source":"dynamic"},
    "permission_suggestions":[{"type":"addRules","rules":[{"toolName":"mcp__nt__chart_zoom"}],"behavior":"allow","destination":"localSettings"}]}}
  ```
- The host answers on stdin:
  ```json
  {"type":"control_response","response":{"subtype":"success","request_id":"<same>",
    "response":{"behavior":"allow","updatedInput":{...}}}}
  ```
- With `stdio`, a bridge tool named `permission_prompt` is **not** hidden: it showed up in
  `init.tools` as an ordinary tool. Under route B the bridge must not register one.

Comparison: route B arrives in the same ordered stream as every other event, carries more
(display name, suggestions, originating MCP server), and has no HTTP request held open while
the user decides. Route B is what both official SDKs use for their `canUseTool` callback and is listed in the
CLI reference. Route A cannot be cancelled by the CLI and holds an MCP call open. See `DECISIONS.md` at the repository root.

### 1.6 Interrupt and shutdown

| Action | Result | Recording |
|---|---|---|
| stdin `{"type":"control_request","request_id":"x","request":{"subtype":"interrupt"}}` | `control_response` success, then a `user` text `[Request interrupted by user]`, then `result` with `subtype:"error_during_execution"`, `terminal_reason:"aborted_streaming"`. **Process stays alive** and takes the next turn. | `06-interrupt` |
| SIGINT | Same interrupt sequence, then the process **exits 0**. | `09-sigint` |
| SIGTERM | Exits 143 within ~0.5 s, no `result`. | `09-sigterm` |
| SIGKILL | Exit -9. Session is resumable. | `08a-crash-sigkill` |
| Close stdin while idle | Exits 0 within ~0.5 s. | `02-multiturn` |
| Close stdin mid-turn | The turn **runs to completion** (17 s in the recording), then exit 0. | `10-close-stdin-midturn` |

So: `Interrupt()` is the control request. `Close()` is interrupt, close stdin, wait briefly,
then SIGTERM, then SIGKILL.

Input errors: a JSON line with an unknown `type` is ignored (`11-bogus-input`). A line that is
not JSON is fatal: `Error parsing streaming input line`, exit 1.

A `control_request` with `subtype:"initialize"` returns the available models, agents, commands,
the account (email, organization, subscription) and the CLI version (`07`). We don't need it
for v1, and it exposes account details the harness has no reason to hold.

### 1.7 Hooks

Hooks are configured under `"hooks"` in a settings file, or inline via `--settings '<json>'`:
`{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"..."}]}]}}`.
With `--include-hook-events` each run produces `system/hook_started` and `system/hook_response`
events (`13-hook-events`).

Verdict: **not needed for v1.** The event stream already reports tool calls and results, and
permission routing already gives the harness a veto. Hooks are shell commands, so using them
would mean running harness-supplied shell on every tool call. Because we pass
`--setting-sources ""`, the user's own hooks do not run inside the companion either.

### 1.8 Detecting "not installed" and "not authenticated"

- Not installed: `exec.LookPath("claude")` fails. Version: `claude --version` prints `2.1.325 (Claude Code)`.
- Not authenticated: `claude auth status` prints JSON and returns in ~90 ms without touching
  the network. Logged in: `{"loggedIn":true,"authMethod":"claude.ai",...}`, exit 0. Logged out:
  `{"loggedIn":false,"authMethod":"none",...}`, **exit 1**. The JSON also contains the user's
  email and organization; `detect/` must read only `loggedIn` and `authMethod` and discard the rest.
- If a session is started while logged out anyway, it does not hang: it emits a synthetic
  assistant message and a `result` with `is_error:true`, `result:"Not logged in · Please run /login"`,
  exit 1 (`12-not-authenticated`).

### 1.9 MCP client behavior (matters for the bridge)

Seen from the probe server in `03`:

- Every request carried our `Authorization: Bearer` header, and `User-Agent: claude-code/2.1.325 (sdk-cli)`.
- The CLI first POSTs a `server/discover` request with protocol version `2026-07-28`. When that
  fails with "method not found" it falls back to `initialize` with `2025-11-25`, then
  `notifications/initialized`, a `GET` for the event stream (405 is accepted), and `tools/list`.
- `tools/call` requests include `_meta: {"claudecode/toolUseId":"toolu_...","progressToken":N}`,
  so the bridge can tie an MCP call to the `ToolCall` event without guessing.
- A wrong token (HTTP 401) marks the server `failed` in `init`; the turn continues without tools.

### 1.10 MCP tools over the control channel (no network at all)

The official SDKs can serve MCP tools without any HTTP server. Verified in
`14-sdk-mcp-over-control`:

- Declare the server as `--mcp-config '{"mcpServers":{"nt":{"type":"sdk","name":"nt"}}}'`.
- The CLI then sends each MCP JSON-RPC message to the host as a control request on stdout:
  `{"type":"control_request","request_id":"<uuid>","request":{"subtype":"mcp_message","server_name":"nt","message":{"jsonrpc":"2.0","id":1,"method":"tools/list"}}}`
- The host answers on stdin:
  `{"type":"control_response","response":{"subtype":"success","request_id":"<same>","response":{"mcp_response":{"jsonrpc":"2.0","id":1,"result":{...}}}}}`.
  For a notification the reply is `{"mcp_response":{"jsonrpc":"2.0","result":{}}}`.
- `init` reports the server as `{"name":"nt","status":"connected","source":"sdk"}`, tools appear as
  `mcp__nt__*`, and `can_use_tool` works the same as with an HTTP server.
- Nothing listens anywhere. There is no port, socket or token for another process to find.
- Limit: this only exists in headless mode. An interactive `claude` (the pop-out PTY view)
  cannot reach a server of type `sdk`; it would need the HTTP form.

### 1.11 Spending cap

`--max-budget-usd <amount>` stops the run when its cost passes the amount
(`15-budget-exhausted`):

- The turn ends with `result` `subtype:"error_max_budget_usd"`, `is_error:true`,
  `terminal_reason:"budget_exhausted"`, `errors:["Reached maximum budget ($0.0001)"]`.
- **The cap is checked between model requests, so it overshoots.** With a cap of $0.0001 the
  recorded run cost $0.00044. A run capped at $0.0005 cost $0.00038 and finished normally.
- The process then **exits with code 1**. The session cannot continue.
- Cost varies run to run with prompt caching, so a cap near the cost of one turn is not a
  reliable way to stop exactly there.

### 1.12 The CLI's own tools, and what subagents change

Probed on 2.1.325 with `--tools <names>` and the `tools` list of `system/init`. None of this
is in a recording; it is from direct runs.

- `--tools "A,B"` enables exactly those built-in tools. **A name the CLI does not know is
  dropped without any message** (`--tools "Read,NoSuchTool"` gives `["Read"]`). The driver
  compares the first turn's tool list with what it asked for and reports the difference.
- Names that exist: `Read`, `Grep`, `Glob`, `Edit`, `Write`, `NotebookEdit`, `Bash`,
  `WebFetch`, `WebSearch`, `Task`. (`--tools default` lists more: `Monitor`, `ToolSearch`,
  the `Cron*` tools, `Workflow` and others. `Grep`, `Glob` and `WebFetch` are not in the
  default list but are enabled when named.)
- **Enabling `Task` removes `WebFetch` from the agent.** With both named, `init.tools` has
  `Task` and no `WebFetch`; the CLI routes fetching through a `web-fetch` subagent instead.
- **A subagent appears to get only the tools the session was given.** With `--tools "Task"`
  alone and every permission prompt auto-denied, a `general-purpose` subagent asked to run a
  shell command and fetch a URL attempted neither and said its only tool was `Agent`. This
  is one run and partly the agent's own account, so treat it as an indication, not a proof.
- **A subagent runs in the background and ends in a second `result`.** One prompt produced
  a `result`, then later a new `system/init` and another `result` when the subagent
  finished. The driver ends a turn at the first `result`, so a late one could be mistaken
  for the end of the next prompt's turn. The SDKs correlate these with message uuids.
  **Until the driver does the same it does not enable the subagents category.**

---

## 2. The Claude Agent SDK

Read: Python `claude-agent-sdk` v0.2.182 (source), TypeScript `@anthropic-ai/claude-agent-sdk`
0.3.325 (typings only; the TS SDK is not open source). Both SDKs are thin wrappers that spawn
the same `claude` binary and speak the protocol in section 1. Facts in this section come from
SDK source and docs, **not from our own runs**, unless a recording is named.

Sources: `claude-agent-sdk-python` `src/claude_agent_sdk/_internal/query.py`,
`_internal/transport/subprocess_cli.py`, `types.py`; `sdk.d.ts` in the npm package;
<https://code.claude.com/docs/en/headless>, <https://code.claude.com/docs/en/cli-reference>.

### 2.1 Concepts and how ours map to them

| SDK concept | Wire form | This driver |
|---|---|---|
| `SDKMessage` union (`system`, `assistant`, `user`, `result`, `stream_event`, ...) | stdout lines | `proto.Message` types |
| `canUseTool` callback returning `{behavior:"allow", updatedInput}` or `{behavior:"deny", message}` | `can_use_tool` control request and response | `wire.ApprovalRequest`, `wire.ApprovalDecision` |
| `query.interrupt()` | `interrupt` control request | `Session.Cancel` |
| In-process "SDK MCP server" (`createSdkMcpServer`) | `mcp_message` control requests | host tools served over the control channel (`mcp.go`) |
| `options.allowedTools`, `permissionMode`, `model`, `mcpServers`, `systemPrompt` | CLI flags | `args.go` |
| Hook callbacks | `hook_callback` control requests, registered in `initialize` | not used in v1 |

The names of our event types follow the prompt (`TextDelta`, `ToolCall`, ...) rather than the
SDK's, because the SDK hands callers raw wire messages and we deliberately hand harnesses
something smaller. The wire layer keeps the SDK's vocabulary so the TS side can line up.

### 2.2 Things the SDKs do that our recordings didn't show

- **`control_cancel_request`** (CLI to host): `{"type":"control_cancel_request","request_id":"..."}`
  withdraws a pending control request, for example a permission prompt made moot by an
  interrupt. The host must stop and send no response. It is modelled (`proto.ControlCancel`,
  `wire.ApprovalCancel`) but **we have no recording of it yet**.
- The Python SDK always echoes `updatedInput` on allow. CLIs before 2.1.207 rejected an allow
  without it. `proto.EncodePermissionResponse` always sends it.
- Allow responses may carry `updatedPermissions` (rules to add, with a `destination` of
  `session`, `localSettings`, ...). "Always allow for this session" could use
  `destination:"session"`. We instead remember the choice in the harness process, so nothing
  the companion approves is ever written into the user's Claude Code settings.
- A permission prompt only reaches the host for calls not already settled by an allow rule,
  a deny rule or the permission mode. Anything in `--allowedTools` never prompts.
- stdin must stay open while permissions or control-channel MCP are in use.
- **Neither SDK passes `-p`**; stream-json input implies headless. Passing it is harmless and
  is what the docs show. We pass it.
- Shutdown in the Python SDK: close stdin, wait 5 s, SIGTERM, wait 5 s, SIGKILL. The grace
  period lets the CLI flush the transcript.
- More event types exist than we recorded (about 40 in the TS union): `tool_progress`,
  `auth_status`, `conversation_reset`, and `system` subtypes `api_retry`, `compact_boundary`,
  `session_state_changed`, `permission_denied`, `task_*`. `type` and `subtype` are open sets,
  which is why `proto.Unknown` exists. `result` error subtypes also include `error_max_turns`
  and `error_max_budget_usd`; `terminal_reason` also takes `aborted_tools` and `max_turns`.
- Stdin user messages may carry a top-level `uuid` to correlate with results.
- With `-p` and `--mcp-config`, the CLI waits up to `MCP_TIMEOUT` (30 s) for MCP servers
  before the first turn.

### 2.3 Existing Go wrappers

Anthropic ships no Go SDK. About thirty community ports exist. The most used is
`severity1/claude-agent-sdk-go` (179 stars, MIT, pre-1.0, last commit 2026-10-05, no
cancel handling). Others worth reading for reference: `k1LoW/claude-agent-sdk-go`,
`bpowers/go-claudecode`, `Flohs/claude-agent-sdk-go` (these three handle
`control_cancel_request`). Feature claims here are from reading source, not running it.

**Verdict: write our own**, as the prompt expected. Every one is a single-maintainer project
tracking a protocol that changes weekly, and each exposes the SDK's whole surface where we
want a small closed event set and a policy that defaults to no tools.

### 2.4 Terms (not legal advice)

From <https://code.claude.com/docs/en/legal-and-compliance>:

- Running Claude Code inside a product "requires agreeing to our Commercial Terms of Service"
  and: the binary "must not be modified", you "may not remove, disable, or restrict any
  authentication method built into it", and you "may not pay for, resell, or intermediate Claude
  usage" for end users. "Each end user must authenticate with their own" credentials.
- Developers "may not collect, store, or intermediate Claude.ai credentials or session tokens".
- The page says none of this prevents "an end user from signing in to the unmodified Claude Code
  binary with their own Claude subscription".

Launching the user's own installed, unmodified, already-logged-in `claude` is the pattern the
page leaves open, and it is what this driver does. It does not rule the design out.

Two things for Evan to look at:

1. **Naming.** The same page says: "you can't use the Claude Code or Anthropic names or logos as
   part of your own product, feature, or company name". Keep the name out of product, binary
   and feature names; saying in plain text that something "runs Claude Code" is allowed. The
   code names it only in this driver's directory, which says what the driver drives.
2. **Usage.** Subscription limits "assume ordinary, individual usage". Many sessions at once
   multiply usage on the user's plan. A product that ships this needs the Commercial Terms.

### 2.5 What this means for confinement

- **A scratch `$HOME` logs the CLI out.** Its login lives under the config directory (and, on
  macOS, the keychain). Run with an empty config directory, `auth status` reports
  `loggedIn:false` and a session answers "Not logged in" (recording `12-not-authenticated`).
  A full-box worker with an ephemeral home therefore cannot use the user's subscription login.
- **A host proxy that injects `Authorization` is fine for an API key and not for a
  subscription login.** The terms above forbid a developer to "collect, store, or intermediate
  Claude.ai credentials or session tokens".
- So, for a user on a subscription login, the workable shapes are: the direct topology (the
  CLI runs as the user, with no built-in tools unless opted in), or the split-box topology
  (the CLI runs on the host with its built-in tools off, and shell and file tools are
  host-bridged to a confined, offline runner). Full-box is for API-key use.

---

## 3. Go MCP libraries

**Outcome: the driver uses no MCP library.** Serving tools over the control channel (1.10)
needs four JSON-RPC methods (`initialize`, `ping`, `tools/list`, `tools/call`), which `mcp.go`
implements in about a hundred lines. The comparison below is kept for the day an HTTP tool
server is needed, which is the case for an interactive `claude` in a terminal pane.

| | `modelcontextprotocol/go-sdk` | `mark3labs/mcp-go` |
|---|---|---|
| Version | v1.8.0 (2026-09) | v1.5.0 (2026-10), six releases in five weeks |
| Maintainer | Official MCP organization | Community |
| License | Apache-2.0 (MIT for older contributions) | MIT |
| Tool definition | `mcp.AddTool[In, Out]` infers the schema from Go structs; `server.AddTool` takes a hand-written schema | Builder (`mcp.NewTool(..., mcp.WithString(...))`) or raw schema |
| Transports | stdio, in-memory, streamable HTTP (`http.Handler`), SSE, and a `Transport` interface for custom ones | stdio, streamable HTTP, SSE, in-process |
| Custom listener | Yes, it is a plain `http.Handler` | Yes, via `ServeHTTP` |
| Bearer-token check | Built in (`auth.RequireBearerToken`) | Write your own middleware |
| Loopback Host-header check | On by default | Available |
| Already used in NT repos | go-thinkt, ntduckbox (v1.5, v1.6) | buttplug-mcp, ntfuzz |

**Pick: `modelcontextprotocol/go-sdk`.** It is the official one, and the two things the bridge
needs are first-class: a custom `Transport` (to carry MCP over the control channel, 1.10) and an
`http.Handler` with bearer-token middleware (for the pop-out PTY view). Its JSON Schema
package, `github.com/google/jsonschema-go`, also validates context-item payloads, so the
module needs one schema library, not two.

One trap, from the SDK and CLI docs and not yet tested by us: a tool registered with the typed
`AddTool` and a non-`any` output type returns `structuredContent`, which Claude Code rejects
from a permission-prompt tool. Irrelevant if permissions go over the control channel.

Claude Code's MCP client supports `stdio`, `http`, `sse`, `ws` and `sdk` servers. **There is no
Unix-socket transport** in its documentation, so the prompt's "Unix-socket HTTP endpoint" is
not available; HTTP means loopback TCP.

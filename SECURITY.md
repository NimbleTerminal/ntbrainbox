# Security Policy & Perimeter (`ntbrainbox`)

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
-->

This document says what `ntbrainbox` protects, what it leaves to the application, and what
is known and not closed. The reasoning behind each point is in
[`DECISIONS.md`](./DECISIONS.md); the OS sandbox itself is described in
[`ntconfine`'s `SECURITY.md`](https://github.com/NimbleTerminal/ntconfine/blob/main/SECURITY.md).

## Reporting a Vulnerability

Please **do not** report security vulnerabilities in public GitHub issues.
Send reports privately to **`security@neomantra.net`** with a description of the
issue, affected platform, and a minimal reproduction.

## 1. What is trusted

- **The host process is trusted.** It holds the credentials, the host tools, the approval
  decisions, the budget and the audit log.
- **The worker is the host's own program, and is not trusted to behave.** An agent reads
  files, web pages and tool results, and any of them can steer it. The host treats every
  frame from a worker as untrusted input and treats the worker's own checks as a
  courtesy.
- **The model and what it reads are hostile input.**

## 2. What the host enforces

- **Frames are bounded.** The frame decoder limits line length, and a line it cannot
  interpret is passed on as an unknown frame, not acted on. It and the Claude Code stream
  parser are fuzzed.
- **Nothing is granted by default.** The agent has none of its harness's own tools, no
  access category and no external MCP server unless the host grants it, and nothing is
  inherited from the user's own settings.
- **Host-tool approval.** A host tool not marked read-only runs only against an approval
  the session gave for that tool and those arguments. One approval covers one call and
  lapses when its turn ends. A worker that asks for the tool without one is refused, and
  `Stats.HostToolsRefused` counts it. Read-only is what the host's registry says.
- **Budgets.** Cost, turns, tool calls per turn and turn time are capped by the host.
- **Audit log.** `NewAuditLog` writes hash-chained records; `VerifyAuditLog` detects an
  edited, removed or reordered record. `AuditOptions.RedactArgs` keeps chosen tool
  arguments out of it.

## 3. What the sandbox adds (`Confined`, root module)

- A boxed worker reads and writes its workspace and a private scratch directory, and
  nothing else the host did not name.
- It has no network. With `BoxOptions.ProxySocket` its one way out is a Unix socket the
  host serves (`ServeProxy`), which forwards to named upstreams and adds credentials on
  the host side, so a key never enters the box.
- `Confined` never runs a worker unconfined: where the sandbox is unavailable, the launch
  fails.
- `BoxOptions.GPU`, `Signals` and `Metadata` are off unless asked for, and each widens what
  the worker can reach. `DECISIONS.md` B14 says what the GPU exposes.

## 4. Known and not closed

- **`Direct` has no sandbox.** The harness runs with the user's own rights. With
  `write_files` or `run_commands` granted, approvals are the only limit.
- **Approval of a harness's own tools is asked by the harness.** The session-side check in
  section 2 covers host tools. A harness's built-in tools (its shell, its file edits) run
  inside the worker, so for those the box is the control and the approval is not.
- **Tokens and cost are what the worker reported.** A subverted worker can under-report.
  Tool calls, approvals and timings are counted by the host from what it saw.
- **The proxy box is not verified on Linux.** It needs a 7.1 kernel; this repository's
  tests of it have run on macOS only.
- **A process outside the box can connect to a socket a boxed worker listens on** when the
  GPU is granted on Linux. See `ntconfine`'s `SECURITY.md`, section 6.
- **Not run at all:** Windows, and Linux on x86-64.
- **What an approver is shown comes from the worker.** The tool name and arguments are
  what will run; the title and reason are the harness's wording and can mislead.

## 5. Invariants for reviewers and coding agents

The rules a change must keep are listed in [`AGENTS.md`](./AGENTS.md).

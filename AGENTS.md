# AGENTS.md — ntbrainbox

<!--
Copyright (c) 2026 Neomantra Corp. All rights reserved.
SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial
-->

## Build and test

The repository holds four Go modules: the root, [`pkg/brainbox`](pkg/brainbox), [`pkg/brainbox/drivers/fantasy`](pkg/brainbox/drivers/fantasy) and [`pkg/brainbox/drivers/ds4`](pkg/brainbox/drivers/ds4). The checked-in [`go.work`](go.work) joins them for editing. The Taskfile sets `GOWORK=off`, so each module is built and tested by itself, as a program that imports it would; `ntconfine` comes from the version pinned in [`go.mod`](go.mod).

```sh
task check
```

Or directly, for one module:

```sh
GOWORK=off go vet ./...
GOWORK=off go test -race -count=1 ./...                  # root module, macOS
GOWORK=off CGO_ENABLED=0 go test -count=1 ./...          # root module, Linux
GOWORK=off go -C pkg/brainbox test -race -count=1 ./...
GOWORK=off go -C pkg/brainbox/drivers/fantasy test -race -count=1 ./...
GOWORK=off go -C pkg/brainbox/drivers/ds4 test -race -count=1 ./...
```

- `task test-linux` runs every module on Linux in Docker with the sandbox required.
- `task fuzz` runs the frame and stream parsers' fuzzers.
- `task live` runs the Claude Code driver against the installed CLI. It uses the logged-in account and costs a little, so run it only when asked to.
- The root module's test binary is also the sandbox stage on Linux, and `ntconfine` refuses a stage linked with cgo. That is why the root module is tested without `-race` there.
- Set `NT_REQUIRE_SANDBOX=1` to make a missing sandbox a failure, not a skip. CI does.

## Rules and invariants

- **The MIT modules never import the root module.** Everything under `pkg/brainbox` is MIT; the root is dual-licensed and is the only module that imports `ntconfine`. `TestMITModuleImportsNoAGPLModule` enforces it.
- **Every authored file carries its header.** The copyright line and the SPDX expression of the module the file is in: MIT under `pkg/brainbox`, the dual-license expression elsewhere. `TestSPDXHeaders` enforces it for `.go`, `.md`, `.yml` and `.gitignore` files.
- **The core names no harness.** The `brainbox`, `wire` and `worker` packages must not name a particular agent or vendor; that belongs in a driver's own directory. `TestCoreNamesNoHarness` enforces it, including in examples and comments.
- **`Confined` never runs a worker unconfined.** Where the OS sandbox is unavailable the launch fails. Do not add a fallback.
- **The session is the control, not the worker.** A worker can be subverted by what the agent reads. A host tool that is not read-only runs only against an approval the session itself gave for that tool and those arguments, once ([`hostgate.go`](pkg/brainbox/hostgate.go)). Budgets and the audit log are likewise enforced and written by the host from what it saw.
- **Credentials stay in the host.** A boxed worker reaches an upstream only through the host's proxy socket, which adds the credential on the host side. Nothing puts a key in a worker's environment, arguments or files.
- **The agent gets nothing by default.** No harness tool, access category or external MCP server is available unless the host grants it, and nothing is inherited from the user's own settings.
- **Frames from a worker are untrusted input.** Decoding is bounded and fuzzed (`wire`, `drivers/claude/proto`). A change to either parser keeps its fuzz target passing.
- **Honest status.** The README's status list and [`DECISIONS.md`](DECISIONS.md) B1 say what has been run where. Do not describe something as checked on a platform it has not run on.
- **Decisions are recorded.** A choice a later reader would question goes in [`DECISIONS.md`](DECISIONS.md), with the reason.
- **Changelog is kept by hand.** Every change a user would notice adds a line to [`CHANGELOG.md`](CHANGELOG.md) under **Unreleased**, in the section of the module it changes, in the same change.
- **Generated notices.** Run `task notices` whenever a dependency changes; `task notices-check` (part of `task check`) fails when a `THIRD_PARTY_NOTICES.md` is stale.
- **Test recordings are scrubbed.** The streams under `drivers/claude/testdata` are real CLI output with paths and account details replaced. A new recording gets the same treatment before it is committed.
- **Release order.** `pkg/brainbox` is tagged first (`pkg/brainbox/vX.Y.Z`). Then `task release-pin VERSION=vX.Y.Z` replaces the local `replace` lines with that version, and the two driver modules and the root are tagged from that commit. `task release-ready` and `task release-verify` check each stage; the steps are in `DECISIONS.md` B2. Tagging and pushing are done by a maintainer.

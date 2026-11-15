// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package proto holds the types and parser for Claude Code's stream-json
// protocol, as spoken by `claude -p --input-format stream-json
// --output-format stream-json --verbose`.
//
// Each line the CLI writes becomes one typed [Message] that keeps its raw
// bytes; any line the package does not recognize becomes an [*Unknown]
// instead of an error. The encode functions build the lines a host writes
// back.
//
// The package knows nothing about processes or flags. NOTES-existing.md records the CLI behavior it was
// written against; ../testdata/streams holds the recordings its tests replay.
package proto

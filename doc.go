// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package ntbrainbox runs agent workers inside an OS sandbox. It adds
// confinement to the sessions of the MIT-licensed sub-module
// nimbleterminal.dev/ntbrainbox/pkg/brainbox:
//
//   - [Confined] is a launcher that starts a worker under ntconfine, with its
//     frame stream on file descriptor 3, a workspace, a private scratch
//     directory, and by default no network.
//   - [ServeProxy] is the host end of a worker's only way out: a Unix socket
//     that forwards to a fixed set of upstreams and adds credentials on the
//     host side, so a key never enters the sandbox.
//
// The protocol, the session, host tools, the worker framework, the drivers
// and the unconfined launcher are all in pkg/brainbox, which never imports
// this module. Running without confinement needs nothing from here.
package ntbrainbox

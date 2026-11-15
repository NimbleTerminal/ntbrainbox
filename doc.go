// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

// Package ntbrainbox will run agent workers inside an OS sandbox: the
// ntconfine policy builder for agent workloads, the confined launcher that
// puts a worker's frame stream on file descriptor 3, and the sandboxed tool
// runner. None of that is built yet.
//
// Everything that works today is in the MIT-licensed sub-module
// nimbleterminal.dev/ntbrainbox/pkg/brainbox: the protocol, the session,
// host tools, the worker framework, the drivers, and an unconfined launcher.
// That module never imports this one, so running without confinement needs
// no license from this module.
package ntbrainbox

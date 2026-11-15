// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"nimbleterminal.dev/ntconfine"
)

// BoxOptions describes the sandbox for one agent worker. The zero value,
// apart from WorkerPath, is the tightest box: no workspace, no network, and
// nothing executable but the worker itself.
type BoxOptions struct {
	// WorkerPath is the worker executable: a program that serves the frame
	// protocol on file descriptor 3 (see worker.ServeInherited). Required.
	WorkerPath string
	// StagePath is the ntconfine stage binary used on Linux to lock the
	// process down before the worker starts. Empty means the
	// "ntconfine-stage" binary beside this program. Ignored on macOS.
	StagePath string
	// WorkerArgs are its arguments. The worker gets no environment, so
	// anything it must be told goes here or in the session's init frame.
	WorkerArgs []string

	// Workspace is the directory the agent works in. Empty means none.
	Workspace string
	// ReadOnlyWorkspace lets the agent read the workspace but not change it.
	ReadOnlyWorkspace bool

	// ProxySocket is the host-owned Unix socket that is the worker's only
	// way out to the network (see [ServeProxy]). Empty means no network at
	// all, which is the default.
	ProxySocket string

	// GPU lets the worker compute on the machine's GPU, for a worker that
	// runs a model in its own process. Off by default. It exposes the GPU
	// driver to the worker and nothing else; see ntconfine's SECURITY.md,
	// section 6. Available on Apple silicon Macs only so far: elsewhere a
	// box that asks for it does not start.
	GPU bool

	// ReadPaths and ExecPaths add to what the worker may read and run, for
	// example a toolchain a tool runner needs. Every executable listed can
	// be started by the agent, with the sandbox's rights.
	ReadPaths []string
	ExecPaths []string
	// WritePaths add to what the worker may change, beyond its scratch
	// directory and workspace. Everything listed is the agent's to modify
	// or destroy. It exists for the odd file a runtime insists on writing
	// in a fixed place, such as a lock file; name the file, not its
	// directory.
	WritePaths []string

	// MaxProcesses, MaxOpenFiles and MaxAddressSpace override ntconfine's
	// Linux resource limits when positive.
	MaxProcesses    uint64
	MaxOpenFiles    uint64
	MaxAddressSpace uint64
}

// policy builds the ntconfine policy for a box whose scratch directory is
// scratch. The worker may write the workspace (unless read-only) and the
// scratch directory, read the system's libraries and whatever else was
// listed, and execute itself plus whatever else was listed.
func (o BoxOptions) policy(scratch string) (ntconfine.Policy, error) {
	if o.WorkerPath == "" {
		return ntconfine.Policy{}, errors.New("ntbrainbox: BoxOptions.WorkerPath is required")
	}
	pol := ntconfine.DefaultPolicy(o.WorkerPath, o.ReadPaths...)
	pol.ExecPaths = append(pol.ExecPaths, o.ExecPaths...)
	pol.WritePaths = append([]string{scratch}, o.WritePaths...)
	if o.Workspace != "" {
		if !filepath.IsAbs(o.Workspace) {
			return ntconfine.Policy{}, fmt.Errorf("ntbrainbox: workspace %q must be an absolute path", o.Workspace)
		}
		if o.ReadOnlyWorkspace {
			pol.ReadPaths = append(pol.ReadPaths, o.Workspace)
		} else {
			pol.WritePaths = append(pol.WritePaths, o.Workspace)
		}
	}
	pol.ReadPaths = slices.Compact(pol.ReadPaths)
	// An agent's worker edits files; on Linux that needs this (ntconfine's
	// filter otherwise refuses every open with O_TRUNC). Which files it
	// may write is still only the scratch directory and the workspace.
	pol.AllowTruncate = true
	pol.ProxySocket = o.ProxySocket
	pol.GPU = o.GPU
	pol.MaxProcesses, pol.MaxOpenFiles, pol.MaxAddressSpace = o.MaxProcesses, o.MaxOpenFiles, o.MaxAddressSpace
	// The sandbox is the point of this launcher. It never runs a worker
	// without one; for that there is brainbox.Direct.
	pol.AllowUnsandboxed = false
	if err := pol.Validate(); err != nil {
		return ntconfine.Policy{}, err
	}
	return pol, nil
}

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

// Feature says whether a box has something that not every machine can
// enforce.
type Feature int

const (
	// FeatureAuto, the zero value, turns the feature on where this machine
	// can enforce it and leaves it off where it cannot. The box starts
	// either way; [BoxCapabilities] reports which it will be.
	FeatureAuto Feature = iota
	// FeatureOn requires it: where the machine cannot enforce it, the box
	// does not start.
	FeatureOn
	// FeatureOff leaves it off.
	FeatureOff
)

// BoxOptions describes the sandbox for one agent worker. The zero value,
// apart from WorkerPath, is the tightest box that an agent can still work
// in: no workspace, no network, and nothing executable but the worker
// itself. Signals and Metadata are the two things it turns on by itself,
// where the machine can keep them inside the box.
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
	// driver to the worker; see ntconfine's SECURITY.md, section 6.
	// Available on Apple silicon Macs and on Linux with the NVIDIA driver:
	// elsewhere a box that asks for it does not start.
	GPU bool

	// Signals lets the worker signal the processes it starts, and nothing
	// outside the box. Without it, on Linux, a shell in the box cannot stop
	// a job, a timeout cannot fire and a subprocess cannot be terminated.
	// It needs Linux 6.12 or later; on macOS a boxed worker cannot start a
	// process at all, so there it means nothing. See ntconfine's
	// SECURITY.md, section 7.
	Signals Feature
	// Metadata lets the worker change the mode, timestamps and owner of
	// the files it may write, and of nothing else. Without it, on Linux,
	// touch, chmod, a compiler's linker and git all fail in the box. On
	// Linux it needs an unprivileged user namespace with full rights
	// inside it, which Ubuntu withholds until an AppArmor profile for the
	// stage binary is installed, and most containers withhold outright.
	// See ntconfine's SECURITY.md, section 8.
	Metadata Feature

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
	caps := BoxCapabilities(o)
	// Required features are asked for whatever the machine can do, so that
	// ntconfine refuses the box, with its reason, where it cannot.
	pol.AllowSignals = o.Signals == FeatureOn || o.Signals == FeatureAuto && caps.Signals
	pol.AllowMetadata = o.Metadata == FeatureOn || o.Metadata == FeatureAuto && caps.Metadata
	pol.MaxProcesses, pol.MaxOpenFiles, pol.MaxAddressSpace = o.MaxProcesses, o.MaxOpenFiles, o.MaxAddressSpace
	// The sandbox is the point of this launcher. It never runs a worker
	// without one; for that there is brainbox.Direct.
	pol.AllowUnsandboxed = false
	if err := pol.Validate(); err != nil {
		return ntconfine.Policy{}, err
	}
	return pol, nil
}

// Capabilities says which of the features a box turns on by itself this
// machine can enforce.
type Capabilities struct {
	// Signals is whether a box here can let its worker signal the
	// processes it starts.
	Signals bool
	// Metadata is whether a box here can let its worker change the mode
	// and timestamps of its own files. When it is false, MetadataReason
	// says what stops it, in words an administrator can act on.
	Metadata       bool
	MetadataReason string
}

// BoxCapabilities reports what a box built from opts can have on this
// machine. Only opts.StagePath matters. A program can use it to tell its
// user, before an agent starts, that tools such as git will not work in the
// box and why. The first call runs the stage once to find out.
func BoxCapabilities(opts BoxOptions) Capabilities {
	var c Capabilities
	sup := ntconfine.Probe()
	if !sup.Available {
		c.MetadataReason = sup.Detail
		return c
	}
	c.Signals = sup.Signals
	if err := ntconfine.MetadataAvailable(ntconfine.HelperConfig{StagePath: opts.StagePath}); err != nil {
		c.MetadataReason = err.Error()
	} else {
		c.Metadata = true
	}
	return c
}

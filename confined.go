// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"nimbleterminal.dev/ntconfine"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
)

// ErrUnavailable means this machine cannot enforce the box that was asked
// for. A confined launcher never falls back to running without one.
var ErrUnavailable = ntconfine.ErrUnavailable

// Confined returns a launcher that runs a worker inside an OS sandbox
// (Landlock and seccomp on Linux, sandbox-exec on macOS, through ntconfine).
// The worker's frame stream is its file descriptor 3. Each launch gets its
// own scratch directory, which is the worker's home and temporary directory
// and is removed when the worker is gone.
//
// If the sandbox cannot be enforced as asked, Launch fails with
// [ErrUnavailable]. It does not run the worker unconfined.
func Confined(opts BoxOptions) brainbox.Launcher { return &confinedLauncher{opts: opts} }

type confinedLauncher struct{ opts BoxOptions }

// Topology reports full-box when the worker has a workspace it can change or
// a way out to the network, and split-box for the offline tool-runner shape.
func (l *confinedLauncher) Topology() wire.Topology {
	if l.opts.ProxySocket == "" {
		return wire.TopologySplitBox
	}
	return wire.TopologyFullBox
}

func (l *confinedLauncher) Launch(context.Context) (brainbox.Worker, error) {
	scratch, err := os.MkdirTemp("", "ntbrainbox-box-")
	if err != nil {
		return nil, fmt.Errorf("ntbrainbox: scratch directory: %w", err)
	}
	// The sandbox rules name real paths; on macOS the temporary directory
	// is reached through a symlink.
	if resolved, err := filepath.EvalSymlinks(scratch); err == nil {
		scratch = resolved
	}
	fail := func(err error) (brainbox.Worker, error) {
		_ = os.RemoveAll(scratch)
		return nil, err
	}
	pol, err := l.opts.policy(scratch)
	if err != nil {
		return fail(err)
	}
	h, err := ntconfine.StartHelper(ntconfine.HelperConfig{
		Policy: pol, WorkerPath: l.opts.WorkerPath, WorkerArgs: l.opts.WorkerArgs, StagePath: l.opts.StagePath,
		// The worker starts in its own scratch directory, not wherever the
		// host happens to be. It can read it, which a GPU runtime needs,
		// and a relative path in the worker lands somewhere it may write.
		Dir: scratch,
	})
	if err != nil {
		return fail(fmt.Errorf("ntbrainbox: start confined worker: %w", err))
	}
	if !h.Enforced() {
		// Unreachable while AllowUnsandboxed is false, and checked anyway:
		// this launcher's one promise is that the worker is confined.
		_ = h.Close()
		return fail(fmt.Errorf("%w: the worker started without enforcement", ErrUnavailable))
	}
	return &confinedWorker{h: h, scratch: scratch, workspace: l.opts.Workspace, done: make(chan struct{})}, nil
}

type confinedWorker struct {
	h         *ntconfine.Helper
	scratch   string
	workspace string

	once sync.Once
	done chan struct{}
}

func (w *confinedWorker) Read(p []byte) (int, error)  { return w.h.Conn.Read(p) }
func (w *confinedWorker) Write(p []byte) (int, error) { return w.h.Conn.Write(p) }

// Close closes the host's end of the stream. The session follows it with
// Kill, which is what ends the worker.
func (w *confinedWorker) Close() error { return w.h.Conn.Close() }

// Kill stops the worker and everything in its process group, then removes
// its scratch directory.
func (w *confinedWorker) Kill() {
	w.once.Do(func() {
		_ = w.h.Close()
		_ = os.RemoveAll(w.scratch)
		close(w.done)
	})
}

// Wait blocks until the worker has been stopped. What the worker wrote to
// its standard error, if anything, is returned as the reason.
func (w *confinedWorker) Wait() error {
	<-w.done
	if msg := w.h.Stderr(); msg != "" {
		return errors.New("worker stderr: " + msg)
	}
	return nil
}

// Dirs tells the session where the worker lives, so the driver uses the
// directories the sandbox allows.
func (w *confinedWorker) Dirs() (workspace, home, tmp string) {
	return w.workspace, w.scratch, w.scratch
}

var (
	_ brainbox.Worker     = (*confinedWorker)(nil)
	_ brainbox.WorkerDirs = (*confinedWorker)(nil)
	_ io.ReadWriteCloser  = (*confinedWorker)(nil)
)

// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package ntbrainbox

import (
	"context"
	"io"
	"net"
	"sync"

	"nimbleterminal.dev/ntbrainbox/wire"
	"nimbleterminal.dev/ntbrainbox/worker"
)

// Launcher brings up a worker and returns the stream to it. Which launcher a
// session uses decides where the agent runs; nothing else about the session
// changes.
type Launcher interface {
	// Topology is reported to the worker in [wire.Init].
	Topology() wire.Topology
	// Launch starts the worker. ctx bounds the launch only, not the
	// worker's life.
	Launch(ctx context.Context) (Worker, error)
}

// Worker is a running worker as its session sees it.
type Worker interface {
	// The frame stream. Close closes the host's end of it.
	io.ReadWriteCloser
	// Kill stops the worker and everything it started, without waiting for
	// it to cooperate. It is safe to call more than once.
	Kill()
	// Wait blocks until the worker is gone and returns how it ended.
	Wait() error
}

// Direct returns a launcher that runs a driver inside the host process with
// no sandbox. The harness the driver starts has the user's own rights, so
// what the agent can touch is decided only by the tools it is given. Use it
// where confinement is unavailable or deliberately not wanted.
//
// A driver serves one session: pass a new driver to each call.
func Direct(d worker.Driver) Launcher { return &directLauncher{d: d} }

type directLauncher struct{ d worker.Driver }

func (*directLauncher) Topology() wire.Topology { return wire.TopologyDirect }

func (l *directLauncher) Launch(context.Context) (Worker, error) {
	host, wk := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	w := &directWorker{Conn: host, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		w.err = worker.Serve(ctx, wk, l.d)
		_ = wk.Close()
	}()
	return w, nil
}

type directWorker struct {
	net.Conn
	cancel context.CancelFunc
	once   sync.Once
	done   chan struct{}
	err    error
}

func (w *directWorker) Kill() {
	w.once.Do(func() {
		w.cancel()
		_ = w.Conn.Close()
	})
}

func (w *directWorker) Wait() error {
	<-w.done
	return w.err
}

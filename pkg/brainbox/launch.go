// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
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

// WorkerDirs is implemented by a [Worker] whose launcher decided where the
// worker lives: the workspace it may use and the per-session scratch
// directories that stand in for a home and a temporary directory. A session
// passes them to the worker in its init frame, so the paths the sandbox
// allows and the paths the driver uses cannot disagree. An empty string
// leaves the session's own setting in place.
type WorkerDirs interface {
	Dirs() (workspace, home, tmp string)
}

// Direct returns a launcher that runs a driver inside the host process with
// no sandbox. The harness the driver starts has the user's own rights, so
// what the agent can touch is decided only by the tools it is given. Use it
// where confinement is unavailable or deliberately not wanted.
//
// A driver serves one session, so this launcher can be launched once: a
// second Launch returns an error. A host that starts sessions repeatedly,
// for a restart or a new conversation, uses [DirectFunc].
func Direct(d worker.Driver) Launcher {
	used := false
	var mu sync.Mutex
	return &directLauncher{newDriver: func() worker.Driver {
		mu.Lock()
		defer mu.Unlock()
		if used {
			return nil
		}
		used = true
		return d
	}, once: true}
}

// DirectFunc is [Direct] for a launcher that is used more than once. Each
// Launch calls newDriver for the driver of that session, so one launcher
// can be kept and handed to every [Start]. newDriver must return a new
// driver each time, and may be called from any goroutine.
func DirectFunc(newDriver func() worker.Driver) Launcher {
	return &directLauncher{newDriver: newDriver}
}

type directLauncher struct {
	newDriver func() worker.Driver
	once      bool // made by Direct: the one driver is spent after a launch
}

func (*directLauncher) Topology() wire.Topology { return wire.TopologyDirect }

func (l *directLauncher) Launch(context.Context) (Worker, error) {
	if l.newDriver == nil {
		return nil, errors.New("brainbox: DirectFunc was given a nil function")
	}
	d := l.newDriver()
	if d == nil {
		if l.once {
			return nil, errors.New("brainbox: a Direct launcher runs one session; use DirectFunc to launch again")
		}
		return nil, errors.New("brainbox: the DirectFunc function returned a nil driver")
	}
	host, wk := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	w := &directWorker{Conn: host, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		w.err = worker.Serve(ctx, wk, d)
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

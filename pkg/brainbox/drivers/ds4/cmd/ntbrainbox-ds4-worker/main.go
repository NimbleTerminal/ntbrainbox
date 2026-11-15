// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Command ntbrainbox-ds4-worker is an agent worker that runs a local model
// with the ds4 engine and speaks the brainbox frame protocol to the host on
// file descriptor 3. It is meant to run inside a sandbox: it needs no
// network, only the model file, the engine library and the GPU.
//
// A confined worker gets no environment, so everything is a flag:
//
//	ntbrainbox-ds4-worker -lib <libds4> -model <gguf> [-ctx N] [-max-tokens N] [-think]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	ds4go "github.com/NimbleMarkets/ds4go"
	"github.com/NimbleMarkets/ds4go/ds4api"

	driver "nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/ds4"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

func main() {
	libPath := flag.String("lib", "", "path to the libds4 shared library (required)")
	model := flag.String("model", "", "path to the model file (required)")
	ctxSize := flag.Int("ctx", 8192, "session context size in tokens")
	maxTokens := flag.Int("max-tokens", 0, "tokens allowed per assistant turn (0 for the driver's default)")
	think := flag.Bool("think", false, "let the model reason before answering")
	noRunLock := flag.Bool("no-run-lock", false, "do not take ds4go's lock file beside the model (for a box where the model's directory is read-only; the host must then make sure only one process loads the model)")
	flag.Parse()
	if *libPath == "" || *model == "" {
		fmt.Fprintln(os.Stderr, "ntbrainbox-ds4-worker: -lib and -model are required")
		os.Exit(2)
	}
	fail := func(what string, err error) {
		fmt.Fprintf(os.Stderr, "ntbrainbox-ds4-worker: %s: %v\n", what, err)
		os.Exit(1)
	}

	if *noRunLock {
		// ds4go refuses to open a model unless it can create a lock file
		// beside it, so that two processes do not load the same model. A
		// boxed worker is given the model read-only and cannot.
		ds4api.SetEngineOpenGuard(nil)
	}
	lib, err := ds4go.Load(*libPath)
	if err != nil {
		fail("load engine library", err)
	}
	ds4go.SetDefaultLibrary(lib)
	engine, err := lib.NewEngine(ds4go.EngineOptions{
		ModelPath:        *model,
		Backend:          ds4go.DetectLibraryBackend(lib),
		ContextSize:      *ctxSize,
		PlacementCtxHint: *ctxSize,
	})
	if err != nil {
		fail("open model", ds4go.EnrichEngineOpenError(err))
	}
	defer engine.Close()

	mode := ds4go.ThinkNone
	if *think {
		mode = ds4go.ThinkHigh
	}
	d := driver.New(driver.Options{
		Engine:      engine,
		ContextSize: *ctxSize,
		ThinkMode:   mode,
		Generate:    ds4go.GenerateOptions{MaxTokens: *maxTokens},
	})
	if err := worker.ServeInherited(context.Background(), d); err != nil {
		fail("serve", err)
	}
}

// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Command ntbrainbox-fantasy-worker is an agent worker meant to run inside a
// sandbox. It runs Fantasy's agent loop against an OpenAI-compatible model
// API that it can reach only through the host's proxy socket, and speaks
// the brainbox frame protocol to the host on file descriptor 3.
//
// It holds no API key. The host's proxy adds the credential to each request
// on the host side; the key this program sends is a placeholder that the
// proxy discards.
//
// A confined worker gets no environment, so everything is a flag:
//
//	ntbrainbox-fantasy-worker -model <id> -proxy-socket <path> [-upstream <name>]
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"charm.land/fantasy/providers/openaicompat"

	driver "nimbleterminal.dev/ntbrainbox/pkg/brainbox/drivers/fantasy"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

func main() {
	model := flag.String("model", "", "model id to ask the API for (required)")
	socket := flag.String("proxy-socket", "", "the host's proxy socket (required)")
	upstream := flag.String("upstream", "models", "name of the proxy upstream that serves the model API")
	maxSteps := flag.Int("max-steps", 0, "model requests allowed per turn (0 for the driver's default)")
	toolImages := flag.Bool("tool-images", false, "pass host tool images to the model as media responses")
	flag.Parse()
	if *model == "" || *socket == "" {
		fmt.Fprintln(os.Stderr, "ntbrainbox-fantasy-worker: -model and -proxy-socket are required")
		os.Exit(2)
	}

	// Every request goes to the proxy socket. The host name in the URL only
	// selects which of the proxy's upstreams receives it.
	provider, err := openaicompat.New(
		openaicompat.WithBaseURL("http://"+*upstream),
		openaicompat.WithAPIKey("held-by-the-host"),
		openaicompat.WithHTTPClient(worker.ProxyClient(*socket)),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ntbrainbox-fantasy-worker:", err)
		os.Exit(1)
	}
	ctx := context.Background()
	lm, err := provider.LanguageModel(ctx, *model)
	if err != nil {
		fmt.Fprintln(os.Stderr, "ntbrainbox-fantasy-worker:", err)
		os.Exit(1)
	}
	if err := worker.ServeInherited(ctx, driver.New(driver.Options{Model: lm, MaxSteps: *maxSteps, ToolImages: *toolImages})); err != nil {
		fmt.Fprintln(os.Stderr, "ntbrainbox-fantasy-worker:", err)
		os.Exit(1)
	}
}

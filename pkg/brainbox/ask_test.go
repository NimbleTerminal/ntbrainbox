// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

func TestAskReturnsTheFinalTextAndSkipsProgress(t *testing.T) {
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		host.Emit(&wire.TextDelta{Turn: p.Turn, Text: "thinking"})
		host.Emit(&wire.TextDelta{Turn: p.Turn, Text: " aloud"})
		return &wire.TurnComplete{Text: "answer to " + p.Text}
	}}
	s := start(t, d, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()

	for _, q := range []string{"one", "two"} { // a second Ask starts from a drained session
		tc, err := s.Ask(ctx, Prompt{Text: q})
		if err != nil {
			t.Fatalf("Ask(%q): %v", q, err)
		}
		if tc.Text != "answer to "+q || tc.Status != wire.StatusSuccess {
			t.Fatalf("Ask(%q) = %+v, want the final text with status success", q, tc)
		}
	}
}

func TestAskCancelsTheTurnWhenItsContextEnds(t *testing.T) {
	started := make(chan struct{})
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		close(started)
		<-ctx.Done()
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()

	type result struct {
		tc  *wire.TurnComplete
		err error
	}
	got := make(chan result, 1)
	go func() {
		tc, err := s.Ask(ctx, Prompt{Text: "slow"})
		got <- result{tc, err}
	}()
	select {
	case r := <-got:
		if !errors.Is(r.err, context.Canceled) {
			t.Fatalf("Ask error = %v, want context.Canceled", r.err)
		}
		if r.tc == nil || r.tc.Status != wire.StatusCancelled {
			t.Fatalf("Ask turn = %+v, want status cancelled", r.tc)
		}
	case <-time.After(wait):
		t.Fatal("Ask did not return after its context was cancelled")
	}
}

func TestAskReportsATurnError(t *testing.T) {
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		return &wire.TurnComplete{Status: wire.StatusError, Error: "model unavailable"}
	}}
	s := start(t, d, Config{})
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()

	tc, err := s.Ask(ctx, Prompt{Text: "q"})
	var turnErr *TurnError
	if !errors.As(err, &turnErr) || turnErr.Message != "model unavailable" {
		t.Fatalf("Ask error = %v, want a *TurnError carrying the worker's message", err)
	}
	if tc == nil || tc.Status != wire.StatusError {
		t.Fatalf("Ask turn = %+v, want the failed turn", tc)
	}
}

func TestAskReportsASessionThatClosesMidTurn(t *testing.T) {
	started := make(chan struct{})
	d := &fakeDriver{prompt: func(ctx context.Context, p *wire.Prompt, host worker.Host) *wire.TurnComplete {
		close(started)
		<-ctx.Done()
		return &wire.TurnComplete{}
	}}
	s := start(t, d, Config{})
	go func() {
		<-started
		_ = s.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()

	// Close may let the turn end as cancelled before the worker goes, or the
	// worker may go first; either way Ask must return an error, not hang.
	_, err := s.Ask(ctx, Prompt{Text: "q"})
	if !errors.Is(err, ErrClosed) && !errors.Is(err, ErrTurnCancelled) {
		t.Fatalf("Ask error = %v, want ErrClosed or ErrTurnCancelled", err)
	}

	if _, err := s.Ask(ctx, Prompt{Text: "again"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("Ask on a closed session = %v, want ErrClosed", err)
	}
}

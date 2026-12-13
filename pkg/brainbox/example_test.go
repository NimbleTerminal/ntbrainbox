// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package brainbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"nimbleterminal.dev/ntbrainbox/pkg/brainbox"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/wire"
	"nimbleterminal.dev/ntbrainbox/pkg/brainbox/worker"
)

// These examples are the README's snippets, compiled and run, so the README
// cannot drift from the API. They use exampleDriver, a stand-in for a real
// driver: it "answers" each prompt by calling the
// chart.zoom tool, if the host offers it, and reporting what came back.
type exampleDriver struct {
	host  worker.Host
	tools []wire.ToolSpec
}

func (d *exampleDriver) Start(_ context.Context, init *wire.Init, host worker.Host) (*wire.Ready, error) {
	d.host, d.tools = host, init.Tools
	return &wire.Ready{Harness: "example", HarnessVersion: "1.0", Session: "example-session"}, nil
}

func (d *exampleDriver) Prompt(ctx context.Context, p *wire.Prompt) *wire.TurnComplete {
	answer := "Nothing to look at."
	for _, spec := range d.tools {
		if spec.Name != "chart.zoom" {
			continue
		}
		// ToolGate asks for approval, reports the call and runs the tool.
		gate := &worker.ToolGate{Host: d.host, Turn: p.Turn}
		out, err := gate.Call(ctx, spec, "call-1", json.RawMessage(`{"from":"14:30","to":"14:35"}`))
		if err != nil {
			return &wire.TurnComplete{Status: wire.StatusError, Error: err.Error()}
		}
		answer = "The chart says: " + out.Text
	}
	d.host.Emit(&wire.TextDelta{Turn: p.Turn, Text: answer})
	return &wire.TurnComplete{Text: answer}
}

func (d *exampleDriver) Close() error { return nil }

type ZoomArgs struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// chartTools is a registry with one tool. Its argument schema is inferred
// from ZoomArgs. It is not read-only, so every call needs approval.
func chartTools() *brainbox.HostTools {
	tools := brainbox.NewHostTools()
	err := brainbox.RegisterFunc(tools,
		wire.ToolSpec{Name: "chart.zoom", Description: "Zoom the chart to a time range."},
		func(ctx context.Context, a ZoomArgs) (any, error) {
			return "a spike between " + a.From + " and " + a.To, nil
		})
	if err != nil {
		panic(err)
	}
	return tools
}

// Start a session, send a prompt and read its events, answering approval
// requests as they arrive.
func Example() {
	ctx := context.Background()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher: brainbox.Direct(&exampleDriver{}), // unconfined; in real use, a real driver
		Tools:    chartTools(),
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer s.Close()

	turn, err := s.Prompt(ctx, brainbox.Prompt{Text: "What happened at 14:32?"})
	if err != nil {
		fmt.Println(err)
		return
	}
	for f := range s.Events() {
		switch f := f.(type) {
		case *wire.TextDelta:
			fmt.Println(f.Text)
		case *wire.ApprovalRequest:
			fmt.Println("approving", f.Tool)
			_ = s.Decide(f.ID, wire.ApprovalDecision{Decision: wire.DecisionAllowOnce})
		case *wire.TurnComplete:
			fmt.Println("turn", f.Turn == turn, f.Status)
			return
		}
	}
	// Output:
	// approving chart.zoom
	// The chart says: a spike between 14:30 and 14:35
	// turn true success
}

// Ask runs one turn to its end. It reads the events itself, so approvals
// are answered by Config.Approve.
func ExampleSession_Ask() {
	ctx := context.Background()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher: brainbox.Direct(&exampleDriver{}),
		Tools:    chartTools(),
		Approve: func(ctx context.Context, req *wire.ApprovalRequest) wire.ApprovalDecision {
			return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
		},
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer s.Close()

	tc, err := s.Ask(ctx, brainbox.Prompt{Text: "What happened at 14:32?"})
	if err != nil {
		fmt.Println(err) // ctx.Err(), a *brainbox.TurnError, or one wrapping brainbox.ErrClosed
		return
	}
	fmt.Println(tc.Text)
	// Output:
	// The chart says: a spike between 14:30 and 14:35
}

// A launcher made with DirectFunc can be launched again, so a host keeps
// one and starts a new session from it whenever the user asks for one.
func ExampleDirectFunc() {
	launcher := brainbox.DirectFunc(func() worker.Driver { return &exampleDriver{} })

	for range 2 {
		s, err := brainbox.Start(context.Background(), brainbox.Config{Launcher: launcher})
		if err != nil {
			fmt.Println(err)
			return
		}
		tc, err := s.Ask(context.Background(), brainbox.Prompt{Text: "Anything?"})
		fmt.Println(tc.Text, err)
		_ = s.Close()
	}
	// Output:
	// Nothing to look at. <nil>
	// Nothing to look at. <nil>
}

// A host tool can return what the model should see: text and images. A
// driver whose harness cannot show images gets the text and a placeholder.
func ExampleContent() {
	png := []byte("\x89PNG...") // the image's bytes
	tools := brainbox.NewHostTools()
	_ = brainbox.RegisterFunc(tools,
		wire.ToolSpec{Name: "chart.snapshot", Description: "A picture of the chart.", ReadOnly: true},
		func(ctx context.Context, a struct{}) (any, error) {
			return []brainbox.Content{
				{Text: "the chart at 14:32"},
				{Image: &brainbox.Image{MediaType: "image/png", Data: png}},
			}, nil
		})

	// What a driver that can show images receives:
	res, _ := tools.CallContent(context.Background(), "chart.snapshot", json.RawMessage(`{}`))
	for _, c := range res.Content {
		if c.Image != nil {
			fmt.Println("image:", c.Image.MediaType, len(c.Image.Data), "bytes")
		} else {
			fmt.Println("text:", c.Text)
		}
	}
	// And one that cannot:
	text, _ := tools.Call(context.Background(), "chart.snapshot", json.RawMessage(`{}`))
	fmt.Println(string(text))
	// Output:
	// text: the chart at 14:32
	// image: image/png 7 bytes
	// "the chart at 14:32\n[image omitted: image/png, 7 bytes]"
}

// An audit log records what the agent did as hash-chained JSON lines.
// RedactArgs removes what must not be kept before a record is written.
func ExampleNewAuditLog() {
	var file bytes.Buffer // in real use, a file the agent cannot write
	log := brainbox.NewAuditLog(&file, brainbox.AuditOptions{
		RedactArgs: func(tool string, args json.RawMessage) json.RawMessage {
			if tool == "chart.zoom" {
				return json.RawMessage(`{"redacted":true}`)
			}
			return args
		},
	})

	ctx := context.Background()
	s, err := brainbox.Start(ctx, brainbox.Config{
		Launcher: brainbox.Direct(&exampleDriver{}),
		Tools:    chartTools(),
		Approve: func(context.Context, *wire.ApprovalRequest) wire.ApprovalDecision {
			return wire.ApprovalDecision{Decision: wire.DecisionAllowOnce}
		},
		Observer: log,
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := s.Ask(ctx, brainbox.Prompt{Text: "What happened at 14:32?"}); err != nil {
		fmt.Println(err)
	}
	_ = s.Close()

	for line := range strings.Lines(file.String()) {
		var rec struct {
			Type string
			Data struct{ Args json.RawMessage }
		}
		_ = json.Unmarshal([]byte(line), &rec)
		if rec.Type == "host_tool_request" {
			fmt.Println(rec.Type, string(rec.Data.Args))
		}
	}

	// Keep Head somewhere the log's writer cannot reach, and compare.
	records, head := log.Head()
	n, h, err := brainbox.VerifyAuditLog(&file)
	fmt.Println(n == records, h == head, err, log.Err())
	// Output:
	// host_tool_request {"redacted":true}
	// true true <nil> <nil>
}

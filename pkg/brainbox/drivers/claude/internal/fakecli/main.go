// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

// Command fakecli stands in for the Claude Code CLI in tests. It replays one
// recording from the driver's testdata: it writes the recorded stdout lines
// in order and, wherever the recording shows a line the host sent, waits for
// the driver to send the equivalent line. It never calls a model.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Environment the tests use to script the fake.
const (
	envFake      = "NTB_FAKE_CLI"        // name of the recording to replay
	envDir       = "NTB_FAKE_DIR"        // directory holding the recordings
	envLoggedOut = "NTB_FAKE_LOGGED_OUT" // make `auth status` report logged out
	envArgvOut   = "NTB_FAKE_ARGV_OUT"   // file to write the launch arguments to
	envPIDOut    = "NTB_FAKE_PID_OUT"    // file to write the fake's pid to
	envStubborn  = "NTB_FAKE_STUBBORN"   // ignore interrupt, stdin close and SIGTERM
	envProbesOut = "NTB_FAKE_PROBES_OUT" // file to append each `auth status` and `--version` run to
)

func main() { fakeCLI(os.Getenv(envFake)) }

type record struct {
	Dir  string          `json:"dir"`
	Line json.RawMessage `json:"line"`
}

func loadRecording(name string) ([]record, error) {
	f, err := os.Open(filepath.Join(os.Getenv(envDir), name+".jsonl"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var recs []record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var r record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return nil, err
		}
		recs = append(recs, r)
	}
	return recs, sc.Err()
}

type line map[string]any

func (l line) str(keys ...string) string {
	var v any = map[string]any(l)
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return ""
		}
		v = m[k]
	}
	s, _ := v.(string)
	return s
}

// key classifies a line the host sends, so the driver's line can be matched
// to the recorded one without comparing content.
func (l line) key() string {
	switch l.str("type") {
	case "user":
		return "user"
	case "control_request":
		return "req:" + l.str("request", "subtype")
	case "control_response":
		return "resp:" + l.str("response", "request_id")
	}
	return "other:" + l.str("type")
}

func fakeCLI(name string) {
	args := os.Args[1:]
	if p := os.Getenv(envProbesOut); p != "" && len(args) > 0 && (args[0] == "auth" || args[0] == "--version") {
		if f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
			fmt.Fprintln(f, strings.Join(args, " "))
			_ = f.Close()
		}
	}
	if len(args) >= 2 && args[0] == "auth" && args[1] == "status" {
		if os.Getenv(envLoggedOut) != "" {
			fmt.Println(`{"loggedIn": false, "authMethod": "none", "email": "must-not-be-read@example.com"}`)
			os.Exit(1)
		}
		fmt.Println(`{"loggedIn": true, "authMethod": "claude.ai", "email": "must-not-be-read@example.com"}`)
		os.Exit(0)
	}
	if len(args) == 1 && args[0] == "--version" {
		fmt.Println("9.9.9 (Fake CLI)")
		os.Exit(0)
	}
	if p := os.Getenv(envArgvOut); p != "" {
		b, _ := json.Marshal(args)
		_ = os.WriteFile(p, b, 0o600)
	}
	if p := os.Getenv(envPIDOut); p != "" {
		_ = os.WriteFile(p, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	stubborn := os.Getenv(envStubborn) != ""
	if stubborn {
		signal.Ignore(syscall.SIGTERM, syscall.SIGINT)
	}

	recs, err := loadRecording(name)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake cli:", err)
		os.Exit(2)
	}
	expectsInit, expectsUser, hasOutput := false, false, false
	for _, r := range recs {
		hasOutput = hasOutput || r.Dir == "out"
		if r.Dir != "in" {
			continue
		}
		var l line
		_ = json.Unmarshal(r.Line, &l)
		expectsInit = expectsInit || l.key() == "req:initialize"
		expectsUser = expectsUser || l.key() == "user"
	}
	if !hasOutput {
		// The recorded CLI refused to start and wrote nothing to stdout.
		fmt.Fprintln(os.Stderr, "Error: Session ID is already in use.")
		os.Exit(1)
	}
	if !expectsUser {
		// A one-shot recording took its prompt as an argument. Wait for the
		// driver's prompt before replaying it.
		recs = append([]record{{Dir: "in", Line: json.RawMessage(`{"type":"user"}`)}}, recs...)
	}

	in := make(chan line)
	go func() {
		defer close(in)
		sc := bufio.NewScanner(os.Stdin)
		sc.Buffer(nil, 16<<20)
		for sc.Scan() {
			var l line
			if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
				fmt.Fprintln(os.Stderr, "Error parsing streaming input line")
				os.Exit(1)
			}
			in <- l
		}
	}()

	out := bufio.NewWriter(os.Stdout)
	emit := func(v any) {
		b, _ := json.Marshal(v)
		out.Write(b)
		out.WriteByte('\n')
		out.Flush()
	}
	remap := map[string]string{} // recorded request id -> the driver's
	var held []line              // received, not yet matched
	// need blocks until the driver has sent a line with the given key.
	need := func(want line) {
		for i, l := range held {
			if l.key() == want.key() {
				held = append(held[:i], held[i+1:]...)
				remap[want.str("request_id")] = l.str("request_id")
				return
			}
		}
		for l := range in {
			switch {
			case l.key() == "req:initialize" && !expectsInit:
				emit(map[string]any{"type": "control_response", "response": map[string]any{
					"subtype": "success", "request_id": l.str("request_id"), "response": map[string]any{}}})
			case stubborn && l.key() == "req:interrupt":
				// Acknowledge nothing and keep going.
			case l.key() == want.key():
				remap[want.str("request_id")] = l.str("request_id")
				return
			default:
				held = append(held, l)
			}
		}
		// stdin closed while a line was still expected.
		if stubborn {
			time.Sleep(time.Hour)
		}
		os.Exit(0)
	}

	for _, r := range recs {
		var l line
		_ = json.Unmarshal(r.Line, &l)
		switch r.Dir {
		case "in":
			need(l)
		case "out":
			if l.str("type") == "control_response" {
				if actual, ok := remap[l.str("response", "request_id")]; ok {
					l["response"].(map[string]any)["request_id"] = actual
				}
			}
			emit(l)
		case "meta":
			if _, crashed := l["signal"]; crashed && l.str("signal") != "INT" {
				os.Exit(137)
			}
			if code, ok := l["exit_code"].(float64); ok && code != 0 {
				os.Exit(1)
			}
		}
	}
	if stubborn {
		time.Sleep(time.Hour)
	}
	for range in {
	}
}

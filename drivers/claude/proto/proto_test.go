// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package proto

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const streamsDir = "../testdata/streams"

// recordedOut returns the CLI stdout lines of one recording.
func recordedOut(t testing.TB, name string) [][]byte {
	t.Helper()
	f, err := os.Open(filepath.Join(streamsDir, name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var lines [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var rec struct {
			Dir  string          `json:"dir"`
			Line json.RawMessage `json:"line"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("%s: bad recording line: %v", name, err)
		}
		if rec.Dir == "out" {
			lines = append(lines, bytes.Clone(rec.Line))
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

func recordingNames(t testing.TB) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(streamsDir, "*.jsonl"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no recordings in %s (err %v)", streamsDir, err)
	}
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = strings.TrimSuffix(filepath.Base(p), ".jsonl")
	}
	return names
}

// Every line the real CLI produced must parse into a typed message that keeps
// its raw bytes.
func TestRecordingsParseCompletely(t *testing.T) {
	for _, name := range recordingNames(t) {
		t.Run(name, func(t *testing.T) {
			for i, line := range recordedOut(t, name) {
				m := Parse(line)
				if u, ok := m.(*Unknown); ok {
					t.Errorf("line %d: unknown wire message (type %q, err %v): %.120s", i, u.Type, u.Err, line)
				}
				if !bytes.Equal(m.RawJSON(), line) {
					t.Errorf("line %d: RawJSON differs from input", i)
				}
			}
		})
	}
}

func TestControlMessages(t *testing.T) {
	mcp, perm := 0, 0
	for _, line := range recordedOut(t, "14-sdk-mcp-over-control") {
		r, ok := Parse(line).(*ControlRequest)
		if !ok {
			continue
		}
		switch r.Request.Subtype {
		case SubtypeMCPMessage:
			mcp++
			if r.RequestID == "" || r.Request.ServerName != "nt" || !json.Valid(r.Request.Message) {
				t.Errorf("mcp_message = %s", line)
			}
		case SubtypeCanUseTool:
			perm++
			if r.Request.ToolName != "mcp__nt__chart_zoom" || r.Request.DisplayName != "Chart Zoom" ||
				r.Request.ToolUseID == "" || r.Request.MCPServer == nil || r.Request.MCPServer.Name != "nt" {
				t.Errorf("can_use_tool = %s", line)
			}
		}
	}
	if mcp != 5 || perm != 1 {
		t.Errorf("recording has %d mcp_message and %d can_use_tool requests, want 5 and 1", mcp, perm)
	}
	c, ok := Parse([]byte(`{"type":"control_cancel_request","request_id":"abc"}`)).(*ControlCancel)
	if !ok || c.RequestID != "abc" {
		t.Errorf("control cancel = %#v", c)
	}
}

func TestParseUnknownAndMalformed(t *testing.T) {
	cases := []struct {
		name, line string
		wantType   string
		wantErr    bool
	}{
		{"new type", `{"type":"brand_new","payload":{"a":[1,2,3]}}`, "brand_new", false},
		{"no type", `{"hello":"world"}`, "", false},
		{"truncated", `{"type":"assistant","message":{"content":[{"type":"te`, "", true},
		{"not json", `Error: something went wrong`, "", true},
		{"array", `[1,2,3]`, "", true},
		{"shape changed", `{"type":"result","num_turns":"three"}`, "result", true},
		{"null", `null`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := Parse([]byte(c.line))
			u, ok := m.(*Unknown)
			if !ok {
				t.Fatalf("got %T, want *Unknown", m)
			}
			if u.Type != c.wantType || (u.Err != nil) != c.wantErr {
				t.Errorf("Type %q Err %v; want Type %q, err %v", u.Type, u.Err, c.wantType, c.wantErr)
			}
			if string(u.RawJSON()) != c.line {
				t.Errorf("raw = %q, want the input", u.RawJSON())
			}
		})
	}
}

func TestParseIgnoresUnknownFields(t *testing.T) {
	m := Parse([]byte(`{"type":"system","subtype":"init","session_id":"s","tools":["a"],"future_field":{"x":1},"model":"m"}`))
	init, ok := m.(*SystemInit)
	if !ok || init.SessionID != "s" || init.Model != "m" || len(init.Tools) != 1 {
		t.Fatalf("got %T %+v", m, m)
	}
}

func TestParseCopiesInput(t *testing.T) {
	line := []byte(`{"type":"result","result":"abc"}`)
	m := Parse(line)
	for i := range line {
		line[i] = 'x'
	}
	if m.(*Result).Result != "abc" || string(m.RawJSON()) != `{"type":"result","result":"abc"}` {
		t.Errorf("message aliases the caller's buffer: %s", m.RawJSON())
	}
}

func TestContentForms(t *testing.T) {
	m := Parse([]byte(`{"type":"user","message":{"role":"user","content":"plain"}}`)).(*User)
	if len(m.Message.Content) != 1 || m.Message.Content[0].Text != "plain" {
		t.Errorf("string content = %+v", m.Message.Content)
	}
	m = Parse([]byte(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t","content":[{"type":"text","text":"a"},{"type":"image"},{"type":"text","text":"b"}]}]}}`)).(*User)
	if got := m.Message.Content[0].Content.Text; got != "a\nb" {
		t.Errorf("block-list tool result text = %q", got)
	}
}

func decodeAll(t testing.TB, r io.Reader, maxLine int) ([]Message, error) {
	t.Helper()
	d := NewDecoder(r)
	d.SetMaxLineBytes(maxLine)
	var out []Message
	for {
		m, err := d.Next()
		if err != nil {
			return out, err
		}
		out = append(out, m)
	}
}

func TestDecoderLineHandling(t *testing.T) {
	in := "{\"type\":\"result\",\"result\":\"one\"}\n\n  \r\n{\"type\":\"result\",\"result\":\"two\"}\r\n{\"type\":\"result\",\"resu"
	msgs, err := decodeAll(t, strings.NewReader(in), 0)
	if err != io.EOF {
		t.Fatalf("err = %v, want io.EOF", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("got %d messages, want 3", len(msgs))
	}
	if msgs[0].(*Result).Result != "one" || msgs[1].(*Result).Result != "two" {
		t.Errorf("results = %s, %s", msgs[0].RawJSON(), msgs[1].RawJSON())
	}
	if u, ok := msgs[2].(*Unknown); !ok || u.Err == nil {
		t.Errorf("truncated last line = %T, want *Unknown with an error", msgs[2])
	}
}

func TestDecoderHugeLine(t *testing.T) {
	big := strings.Repeat("x", 3<<20)
	in := `{"type":"result","result":"` + big + `"}` + "\n" + `{"type":"result","result":"after"}` + "\n"

	msgs, err := decodeAll(t, strings.NewReader(in), 0)
	if err != io.EOF || len(msgs) != 2 {
		t.Fatalf("got %d messages, err %v", len(msgs), err)
	}
	if r, ok := msgs[0].(*Result); !ok || len(r.Result) != len(big) {
		t.Errorf("3 MiB line did not survive intact: %T", msgs[0])
	}

	msgs, err = decodeAll(t, strings.NewReader(in), 1024)
	if err != io.EOF || len(msgs) != 2 {
		t.Fatalf("with limit: got %d messages, err %v", len(msgs), err)
	}
	u, ok := msgs[0].(*Unknown)
	if !ok || !errors.Is(u.Err, ErrLineTooLong) || len(u.RawJSON()) != 1024 {
		t.Errorf("over-limit line = %T, want *Unknown with ErrLineTooLong and 1024 bytes kept", msgs[0])
	}
	if r, ok := msgs[1].(*Result); !ok || r.Result != "after" {
		t.Errorf("line after the over-limit one = %s", msgs[1].RawJSON())
	}
}

func TestDecoderLineExactlyAtLimit(t *testing.T) {
	line := `{"type":"result","result":"abc"}`
	msgs, err := decodeAll(t, strings.NewReader(line+"\n"), len(line))
	if err != io.EOF || len(msgs) != 1 {
		t.Fatalf("got %d messages, err %v", len(msgs), err)
	}
	if _, ok := msgs[0].(*Result); !ok {
		t.Errorf("a line exactly at the limit was rejected: %T", msgs[0])
	}
}

type failingReader struct {
	data []byte
	err  error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if len(f.data) == 0 {
		return 0, f.err
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestDecoderReturnsDataBeforeReadError(t *testing.T) {
	boom := errors.New("pipe broke")
	msgs, err := decodeAll(t, &failingReader{data: []byte(`{"type":"result","result":"x"}`), err: boom}, 0)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the reader's error", err)
	}
	if len(msgs) != 1 {
		t.Fatalf("got %d messages before the error, want 1", len(msgs))
	}
}

func TestEncodeLines(t *testing.T) {
	decode := func(b []byte) map[string]any {
		t.Helper()
		if !bytes.HasSuffix(b, []byte("\n")) || bytes.Count(b, []byte("\n")) != 1 {
			t.Fatalf("not exactly one line: %q", b)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}

	got := decode(EncodeUserTurn("line one\nline \"two\""))
	want := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": "line one\nline \"two\""}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("user turn = %v", got)
	}

	got = decode(EncodeInitialize("i1"))
	want = map[string]any{"type": "control_request", "request_id": "i1", "request": map[string]any{"subtype": "initialize", "hooks": nil}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("initialize = %v", got)
	}

	got = decode(EncodeInterrupt("r1"))
	want = map[string]any{"type": "control_request", "request_id": "r1", "request": map[string]any{"subtype": "interrupt"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("interrupt = %v", got)
	}

	resp := func(m map[string]any) map[string]any {
		outer := m["response"].(map[string]any)
		if m["type"] != "control_response" || outer["subtype"] != "success" || outer["request_id"] != "q" {
			t.Errorf("envelope = %v", m)
		}
		return outer["response"].(map[string]any)
	}

	got = resp(decode(EncodePermissionAllow("q", json.RawMessage(`{"a":1}`))))
	if !reflect.DeepEqual(got, map[string]any{"behavior": "allow", "updatedInput": map[string]any{"a": 1.0}}) {
		t.Errorf("allow = %v", got)
	}
	for _, bad := range []json.RawMessage{nil, json.RawMessage(`{broken`)} {
		got = resp(decode(EncodePermissionAllow("q", bad)))
		if !reflect.DeepEqual(got["updatedInput"], map[string]any{}) {
			t.Errorf("allow with input %q = %v, want an empty object", bad, got)
		}
	}
	got = resp(decode(EncodePermissionDeny("q", "")))
	if got["behavior"] != "deny" || got["message"] == "" {
		t.Errorf("deny without a reason = %v, want a default message", got)
	}
	got = resp(decode(EncodePermissionDeny("q", "not now")))
	if got["message"] != "not now" {
		t.Errorf("deny message = %v", got)
	}

	got = resp(decode(EncodeMCPResponse("q", json.RawMessage(`{"jsonrpc":"2.0","id":3,"result":{}}`))))
	if !reflect.DeepEqual(got, map[string]any{"mcp_response": map[string]any{"jsonrpc": "2.0", "id": 3.0, "result": map[string]any{}}}) {
		t.Errorf("mcp response = %v", got)
	}
	got = resp(decode(EncodeMCPResponse("q", nil)))
	if !reflect.DeepEqual(got, map[string]any{"mcp_response": map[string]any{"jsonrpc": "2.0", "result": map[string]any{}}}) {
		t.Errorf("mcp notification ack = %v", got)
	}
	m := decode(EncodeControlError("q", "no such server"))
	if !reflect.DeepEqual(m["response"], map[string]any{"subtype": "error", "request_id": "q", "error": "no such server"}) {
		t.Errorf("control error = %v", m)
	}
}

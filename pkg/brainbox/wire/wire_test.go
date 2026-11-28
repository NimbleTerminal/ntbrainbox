// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: MIT

package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// sampleFrames has one populated frame of every type.
func sampleFrames() []Frame {
	return []Frame{
		&Init{Protocol: ProtocolVersion, Topology: TopologyDirect, Workspace: "/w", Home: "/h", Tmp: "/t", Model: "m",
			SystemPrompt: "be brief", Resume: "sess-1", Config: map[string]string{"k": "v"}, MaxCostUSD: 1.5,
			Access: []Access{AccessReadFiles, AccessRunCommands},
			MCPServers: []MCPServer{
				{Name: "docs", Command: "/usr/bin/docs-mcp", Args: []string{"--stdio"}, Env: map[string]string{"A": "b"}},
				{Name: "web", URL: "https://example.com/mcp", Headers: map[string]string{"X-K": "v"}}},
			Tools: []ToolSpec{{Name: "chart.zoom", Title: "Zoom", Description: "Zoom the chart.",
				InputSchema: json.RawMessage(`{"type":"object"}`), ReadOnly: true}}},
		&Prompt{Turn: "t1", Text: "hi", Attachments: []Attachment{{MediaType: "image/png", Data: []byte{0, 1, 2, 255}, Name: "a.png"}},
			OutputSchema: json.RawMessage(`{"type":"object"}`), Tools: &[]string{"chart.zoom"}},
		&Prompt{Turn: "t2", Text: "no tools this turn", Tools: &[]string{}},
		&Cancel{Turn: "t1"},
		&HostToolResponse{ID: "h1", Result: json.RawMessage(`{"ok":true}`)},
		&HostToolResponse{ID: "h2", Error: "no such series"},
		&HostToolResponse{ID: "h3", Content: []Content{{Text: "view"}, {Image: &Image{MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G', 0, 0xff}}}}},
		&ApprovalDecision{ID: "a1", Decision: DecisionAllowOnce, Basis: BasisTrust, Subject: "zoom to 14:00", Args: json.RawMessage(`{"from":"a"}`)},
		&ApprovalDecision{ID: "a2", Decision: DecisionDeny, Basis: BasisPolicy, Subject: "zoom", Message: "not now"},
		&Close{},
		&Ready{Protocol: ProtocolVersion, Harness: "example", HarnessVersion: "1.2", Session: "sess-1", Model: "m",
			Capabilities: []string{CapResume, CapUsage}, Access: []Access{AccessReadFiles}},
		&Status{Turn: "t1", Phase: PhaseThinking, ThinkingTokens: 50},
		&ThoughtDelta{Turn: "t1", Text: "hmm"},
		&TextDelta{Turn: "t1", Message: "m1", Text: "hello"},
		&Tool{Turn: "t1", ID: "c1", Name: "chart.zoom", Host: true, Phase: ToolStarted, Args: json.RawMessage(`{"from":"a"}`)},
		&Tool{Turn: "t1", ID: "c1", Name: "chart.zoom", Host: true, Phase: ToolCompleted, Result: "ok", IsError: true},
		&HostToolRequest{ID: "h1", Turn: "t1", ToolCall: "c1", Name: "chart.zoom", Args: json.RawMessage(`{"from":"a"}`)},
		&ApprovalRequest{ID: "a1", Turn: "t1", Tool: "chart.zoom", Host: true, ToolCall: "c1",
			Args: json.RawMessage(`{"from":"a"}`), Title: "Zoom chart", Reason: "changes the view"},
		&ApprovalCancel{ID: "a1"},
		&TurnComplete{Turn: "t1", Status: StatusSuccess, Text: "done", Output: json.RawMessage(`{"n":1}`),
			Usage: &Usage{InputTokens: 2, OutputTokens: 8, CacheReadTokens: 3, CacheWriteTokens: 4}, CostUSD: 0.01,
			DurationMS: 990, Denied: []string{"c2"}},
		&TurnComplete{Turn: "t2", Status: StatusError, Error: "Not logged in", ErrorKind: ErrNotAuthenticated},
		&Error{Kind: ErrProtocol, Message: "bad frame", Fatal: true},
	}
}

func TestEveryFrameTypeRoundTrips(t *testing.T) {
	seen := map[string]bool{}
	for _, f := range sampleFrames() {
		seen[f.FrameType()] = true
		line, err := Encode(f)
		if err != nil {
			t.Fatalf("%s: %v", f.FrameType(), err)
		}
		if !bytes.HasSuffix(line, []byte("\n")) || bytes.Count(line, []byte("\n")) != 1 {
			t.Errorf("%s: not exactly one line: %q", f.FrameType(), line)
		}
		if !bytes.HasPrefix(line, []byte(`{"type":"`+f.FrameType()+`"`)) {
			t.Errorf("%s: type is not the first property: %s", f.FrameType(), line)
		}
		got := Decode(line)
		if !reflect.DeepEqual(got, f) {
			t.Errorf("%s: round trip changed the frame:\n sent %#v\n got  %#v", f.FrameType(), f, got)
		}
	}
	// The sample list must cover the whole protocol, or this test proves little.
	for _, typ := range []string{TypeInit, TypePrompt, TypeCancel, TypeHostToolResponse, TypeApprovalDecision, TypeClose,
		TypeReady, TypeStatus, TypeThoughtDelta, TypeTextDelta, TypeTool, TypeHostToolRequest, TypeApprovalRequest,
		TypeApprovalCancel, TypeTurnComplete, TypeError} {
		if !seen[typ] {
			t.Errorf("no sample frame of type %s", typ)
		}
		if f := newFrame(typ); f == nil || f.FrameType() != typ {
			t.Errorf("newFrame(%q) = %v", typ, f)
		}
	}
}

// These strings are the wire format. Changing one is a protocol change.
func TestGoldenEncoding(t *testing.T) {
	for want, f := range map[string]Frame{
		`{"type":"close"}`:                                                                         &Close{},
		`{"type":"cancel","turn":"t1"}`:                                                            &Cancel{Turn: "t1"},
		`{"type":"text_delta","turn":"t1","message":"m","text":"hi"}`:                              &TextDelta{Turn: "t1", Message: "m", Text: "hi"},
		`{"type":"approval_decision","id":"a1","decision":"allow_session"}`:                        &ApprovalDecision{ID: "a1", Decision: DecisionAllowSession},
		`{"type":"host_tool_request","id":"h1","turn":"t1","name":"chart.zoom","args":{"to":"b"}}`: &HostToolRequest{ID: "h1", Turn: "t1", Name: "chart.zoom", Args: json.RawMessage(`{"to":"b"}`)},
		// "No tools this turn" and "all tools" must not look alike on the wire.
		`{"type":"prompt","turn":"t1","text":"hi","tools":[]}`:                                               &Prompt{Turn: "t1", Text: "hi", Tools: &[]string{}},
		`{"type":"prompt","turn":"t1","text":"hi"}`:                                                          &Prompt{Turn: "t1", Text: "hi"},
		`{"type":"turn_complete","turn":"t1","status":"cancelled"}`:                                          &TurnComplete{Turn: "t1", Status: StatusCancelled},
		`{"type":"init","protocol":1,"topology":"split_box"}`:                                                &Init{Protocol: 1, Topology: TopologySplitBox},
		`{"type":"tool","turn":"t1","id":"c1","name":"bash","phase":"started","args":{"command":"go test"}}`: &Tool{Turn: "t1", ID: "c1", Name: "bash", Phase: ToolStarted, Args: json.RawMessage(`{"command":"go test"}`)},
	} {
		got, err := Encode(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSuffix(string(got), "\n") != want {
			t.Errorf("encoding changed:\n got %s want %s", got, want)
		}
	}
}

func TestDecodeUnknownAndMalformed(t *testing.T) {
	cases := []struct {
		name, line, wantType string
		wantErr              bool
	}{
		{"type from a later version", `{"type":"telepathy","turn":"t1"}`, "telepathy", false},
		{"no type", `{"turn":"t1"}`, "", false},
		{"truncated", `{"type":"text_delta","turn":"t`, "", true},
		{"not json", `panic: runtime error`, "", true},
		{"array", `[1]`, "", true},
		{"shape changed", `{"type":"status","thinking_tokens":"many"}`, "status", true},
		{"null", `null`, "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u, ok := Decode([]byte(c.line)).(*Unknown)
			if !ok {
				t.Fatalf("got %T, want *Unknown", Decode([]byte(c.line)))
			}
			if u.Type != c.wantType || (u.Err != nil) != c.wantErr || string(u.Raw) != c.line {
				t.Errorf("Unknown{Type %q, Err %v, Raw %q}", u.Type, u.Err, u.Raw)
			}
		})
	}
	// Unknown properties on a known frame are ignored.
	f, ok := Decode([]byte(`{"type":"cancel","turn":"t9","added_later":[1,2]}`)).(*Cancel)
	if !ok || f.Turn != "t9" {
		t.Errorf("frame with an unknown property = %#v", f)
	}
}

type foreignFrame struct{}

func (foreignFrame) FrameType() string { return "exit" }

func TestEncodeRefusesWhatIsNotAFrame(t *testing.T) {
	if _, err := Encode(foreignFrame{}); err == nil {
		t.Error("a frame type outside the protocol was encoded")
	}
	if _, err := Encode(nil); err == nil {
		t.Error("nil was encoded")
	}
	if _, err := Encode(&Unknown{Raw: json.RawMessage("not json\nsecond line")}); err == nil {
		t.Error("an Unknown that is not JSON was encoded; it would corrupt the stream")
	}
	// A well-formed unknown frame can be passed along unchanged.
	raw := `{"type":"telepathy","x":1}`
	if b, err := Encode(Decode([]byte(raw))); err != nil || string(b) != raw+"\n" {
		t.Errorf("relay of an unknown frame = %q, %v", b, err)
	}
	// Newlines inside strings are escaped, so one frame is always one line.
	b, _ := Encode(&TextDelta{Turn: "t", Text: "a\nb\r\nc"})
	if bytes.Count(b, []byte("\n")) != 1 {
		t.Errorf("a frame with newlines in its text spans lines: %q", b)
	}
}

func readAll(t testing.TB, r io.Reader, maxLine int) ([]Frame, error) {
	t.Helper()
	c := NewConn(struct {
		io.Reader
		io.Writer
	}{r, io.Discard})
	c.SetMaxFrameBytes(maxLine)
	var out []Frame
	for {
		f, err := c.Read()
		if err != nil {
			return out, err
		}
		out = append(out, f)
	}
}

func TestConnReadLineHandling(t *testing.T) {
	in := "{\"type\":\"cancel\",\"turn\":\"one\"}\n\n  \r\n{\"type\":\"cancel\",\"turn\":\"two\"}\r\n{\"type\":\"cancel\",\"tu"
	frames, err := readAll(t, strings.NewReader(in), 0)
	if err != io.EOF || len(frames) != 3 {
		t.Fatalf("got %d frames, err %v; want 3 and io.EOF", len(frames), err)
	}
	if frames[0].(*Cancel).Turn != "one" || frames[1].(*Cancel).Turn != "two" {
		t.Errorf("frames = %#v %#v", frames[0], frames[1])
	}
	if u, ok := frames[2].(*Unknown); !ok || u.Err == nil {
		t.Errorf("truncated last line = %T, want *Unknown with an error", frames[2])
	}
}

func TestConnFrameSizeLimit(t *testing.T) {
	big := strings.Repeat("x", 3<<20)
	in := `{"type":"text_delta","turn":"t","text":"` + big + `"}` + "\n" + `{"type":"cancel","turn":"after"}` + "\n"

	frames, err := readAll(t, strings.NewReader(in), 0)
	if err != io.EOF || len(frames) != 2 {
		t.Fatalf("got %d frames, err %v", len(frames), err)
	}
	if d, ok := frames[0].(*TextDelta); !ok || len(d.Text) != len(big) {
		t.Errorf("a 3 MiB frame did not survive intact: %T", frames[0])
	}

	frames, err = readAll(t, strings.NewReader(in), 1024)
	if err != io.EOF || len(frames) != 2 {
		t.Fatalf("with a limit: got %d frames, err %v", len(frames), err)
	}
	if u, ok := frames[0].(*Unknown); !ok || !errors.Is(u.Err, ErrLineTooLong) || len(u.Raw) != 1024 {
		t.Errorf("over-limit frame = %T, want *Unknown with ErrLineTooLong and 1024 bytes kept", frames[0])
	}
	if c, ok := frames[1].(*Cancel); !ok || c.Turn != "after" {
		t.Errorf("the frame after an over-limit one was lost or damaged: %#v", frames[1])
	}

	exact := `{"type":"cancel","turn":"t1"}`
	frames, _ = readAll(t, strings.NewReader(exact+"\n"), len(exact))
	if _, ok := frames[0].(*Cancel); !ok {
		t.Errorf("a frame exactly at the limit was rejected: %T", frames[0])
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

func TestConnReturnsDataBeforeReadError(t *testing.T) {
	boom := errors.New("pipe broke")
	frames, err := readAll(t, &failingReader{data: []byte(`{"type":"close"}`), err: boom}, 0)
	if !errors.Is(err, boom) || len(frames) != 1 {
		t.Fatalf("got %d frames, err %v; want 1 frame then the reader's error", len(frames), err)
	}
}

// Frames written from many goroutines must not interleave.
func TestConnConcurrentWritesStayWhole(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	c := NewConn(struct {
		io.Reader
		io.Writer
	}{strings.NewReader(""), writerFunc(func(p []byte) (int, error) {
		// Land each write in two halves with a yield between, so two writes
		// that are not serialized by Conn would interleave.
		half := len(p) / 2
		mu.Lock()
		buf.Write(p[:half])
		mu.Unlock()
		runtime.Gosched()
		mu.Lock()
		buf.Write(p[half:])
		mu.Unlock()
		return len(p), nil
	})})
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				if err := c.Write(&TextDelta{Turn: "t", Text: strings.Repeat(string(rune('a'+g)), 300)}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	frames, err := readAll(t, &buf, 0)
	if err != io.EOF || len(frames) != 1600 {
		t.Fatalf("got %d frames, err %v; want 1600", len(frames), err)
	}
	for _, f := range frames {
		d, ok := f.(*TextDelta)
		if !ok || len(d.Text) != 300 || strings.Trim(d.Text, d.Text[:1]) != "" {
			t.Fatalf("a frame was damaged by a concurrent write: %#v", f)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (w writerFunc) Write(p []byte) (int, error) { return w(p) }

func FuzzDecode(f *testing.F) {
	for _, fr := range sampleFrames() {
		b, _ := Encode(fr)
		f.Add(b)
	}
	for _, s := range []string{``, `null`, `{}`, `[]`, `{"type":`, `{"type":7}`, `{"type":"prompt","attachments":[{"data":"!!"}]}`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, line []byte) {
		fr := Decode(line)
		if fr == nil {
			t.Fatal("Decode returned nil")
		}
		if u, ok := fr.(*Unknown); ok {
			if !bytes.Equal(u.Raw, bytes.TrimRight(line, "\r\n")) {
				t.Fatalf("Unknown does not hold the line: %q vs %q", u.Raw, line)
			}
			return
		}
		// Anything understood must survive being sent on: encoding it,
		// decoding that and encoding again gives the same bytes. (Comparing
		// the structs instead would trip over an empty list, which is
		// omitted on the wire and so comes back nil.)
		out, err := Encode(fr)
		if err != nil {
			t.Fatalf("decoded frame %T does not encode: %v", fr, err)
		}
		again := Decode(out)
		if again.FrameType() != fr.FrameType() {
			t.Fatalf("re-encoding changed the frame type from %s to %s", fr.FrameType(), again.FrameType())
		}
		out2, err := Encode(again)
		if err != nil || !bytes.Equal(out, out2) {
			t.Fatalf("encoding is not stable (err %v):\n%s%s", err, out, out2)
		}
	})
}

type chunkReader struct {
	data []byte
	rng  *rand.Rand
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.EOF
	}
	n := min(1+c.rng.IntN(64), len(c.data), len(p))
	copy(p, c.data[:n])
	c.data = c.data[n:]
	return n, nil
}

// However the stream is split across reads and wherever it is cut off, the
// reader must return the same lines as reading it whole, and lose none.
func FuzzLineReaderSplits(f *testing.F) {
	var stream []byte
	for _, fr := range sampleFrames() {
		b, _ := Encode(fr)
		stream = append(stream, b...)
	}
	f.Add(stream, uint64(1), uint16(0))
	f.Add(stream, uint64(7), uint16(333))
	f.Add([]byte("{\"type\":\"close\"}\n\n\r\n{\"type\":\"clo"), uint64(2), uint16(0))
	f.Fuzz(func(t *testing.T, data []byte, seed uint64, cut uint16) {
		if cut > 0 && int(cut) < len(data) {
			data = data[:cut]
		}
		lines := func(r io.Reader) [][]byte {
			lr := NewLineReader(r)
			var out [][]byte
			for {
				line, _, err := lr.Next()
				if err != nil {
					if err != io.EOF {
						t.Fatalf("read error: %v", err)
					}
					return out
				}
				out = append(out, bytes.Clone(line))
			}
		}
		whole := lines(bytes.NewReader(data))
		split := lines(&chunkReader{data: data, rng: rand.New(rand.NewPCG(seed, 1))})
		if len(whole) != len(split) {
			t.Fatalf("whole read gave %d lines, split read gave %d", len(whole), len(split))
		}
		for i := range whole {
			if !bytes.Equal(whole[i], split[i]) {
				t.Fatalf("line %d differs between whole and split reads", i)
			}
		}
		n := 0
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) > 0 {
				n++
			}
		}
		if len(whole) != n {
			t.Fatalf("stream has %d non-blank lines, reader returned %d", n, len(whole))
		}
	})
}

func TestHostToolResponseContentRoundTrip(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0xff}
	line, err := Encode(&HostToolResponse{ID: "h1", Content: []Content{{Text: "caption"}, {Image: &Image{MediaType: "image/png", Data: png}}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"data":"iVBORw0KGgoA/w=="`) {
		t.Errorf("image bytes are not base64 on the wire: %s", line)
	}
	got, ok := Decode(bytes.TrimSpace(line)).(*HostToolResponse)
	if !ok || len(got.Content) != 2 || got.Content[0].Text != "caption" || got.Content[1].Image == nil ||
		got.Content[1].Image.MediaType != "image/png" || !bytes.Equal(got.Content[1].Image.Data, png) {
		t.Fatalf("decoded = %+v", got)
	}
	if got.Result != nil || got.Error != "" {
		t.Errorf("content response also carries a result or error: %+v", got)
	}
}

func TestContentText(t *testing.T) {
	got := ContentText([]Content{{Text: "caption"}, {Image: &Image{MediaType: "image/png", Data: make([]byte, 12)}}, {Text: "t", Image: &Image{MediaType: "image/jpeg", Data: []byte{1}}}})
	want := "caption\n[image omitted: image/png, 12 bytes]\nt\n[image omitted: image/jpeg, 1 bytes]"
	if got != want {
		t.Errorf("ContentText = %q, want %q", got, want)
	}
}

// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package proto

import (
	"bytes"
	"io"
	"math/rand/v2"
	"testing"
)

// seedLines adds a few lines of every recording, capped in size so the corpus
// stays quick to mutate.
func seedLines(f *testing.F, add func(line []byte)) {
	for _, name := range recordingNames(f) {
		for i, line := range recordedOut(f, name) {
			if i < 40 && len(line) < 4096 {
				add(line)
			}
		}
	}
	for _, s := range []string{
		``, `null`, `{}`, `[]`, `"type"`, `{"type":`, `{"type":"user","message":{"content":7}}`,
		`{"type":"brand_new","x":1}`, `{"type":"control_request","request":{"subtype":"can_use_tool","mcp_server":null}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":{"odd":true}}]}}`,
	} {
		add([]byte(s))
	}
}

// Parse must accept any bytes without panicking and always hand back the
// exact line.
func FuzzParse(f *testing.F) {
	seedLines(f, func(line []byte) { f.Add(line) })
	f.Fuzz(func(t *testing.T, line []byte) {
		m := Parse(line)
		if m == nil {
			t.Fatal("Parse returned nil")
		}
		want := bytes.TrimRight(line, "\r\n")
		if !bytes.Equal(m.RawJSON(), want) {
			t.Fatalf("RawJSON %q differs from input %q", m.RawJSON(), want)
		}
	})
}

// chunkReader returns its data in pieces of pseudo-random size.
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

// However the byte stream is split across reads, and wherever it is cut off,
// the decoder must produce the same messages as reading it whole.
func FuzzDecoderSplits(f *testing.F) {
	var stream []byte
	seedLines(f, func(line []byte) {
		stream = append(append(stream, line...), '\n')
		if len(stream) > 8192 {
			f.Add(stream, uint64(len(stream)), uint16(0))
			stream = nil
		}
	})
	f.Add(stream, uint64(1), uint16(7))
	f.Add([]byte("{\"type\":\"result\"}\n\n\r\n{\"type\":\"res"), uint64(2), uint16(0))

	f.Fuzz(func(t *testing.T, data []byte, seed uint64, cut uint16) {
		if int(cut) < len(data) && cut > 0 {
			data = data[:cut]
		}
		whole, err := decodeAll(t, bytes.NewReader(data), 0)
		if err != io.EOF {
			t.Fatalf("whole read: err %v", err)
		}
		split, err := decodeAll(t, &chunkReader{data: data, rng: rand.New(rand.NewPCG(seed, 1))}, 0)
		if err != io.EOF {
			t.Fatalf("split read: err %v", err)
		}
		if len(whole) != len(split) {
			t.Fatalf("whole read gave %d messages, split read gave %d", len(whole), len(split))
		}
		for i := range whole {
			if !bytes.Equal(whole[i].RawJSON(), split[i].RawJSON()) {
				t.Fatalf("message %d differs between whole and split reads", i)
			}
		}
		// No non-blank line may be lost.
		n := 0
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			if len(bytes.TrimSpace(line)) > 0 {
				n++
			}
		}
		if len(whole) != n {
			t.Fatalf("stream has %d non-blank lines, decoder returned %d", n, len(whole))
		}
	})
}

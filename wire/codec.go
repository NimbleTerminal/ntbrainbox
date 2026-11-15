// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package wire

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
)

// DefaultMaxLineBytes is the longest line a [LineReader] keeps unless told
// otherwise.
const DefaultMaxLineBytes = 64 << 20

// ErrLineTooLong reports a line longer than the reader's limit.
var ErrLineTooLong = errors.New("wire: line exceeds maximum length")

// Encode returns f as one line, newline included.
func Encode(f Frame) ([]byte, error) {
	if u, ok := f.(*Unknown); ok {
		if !json.Valid(u.Raw) {
			return nil, errors.New("wire: cannot encode an Unknown frame that is not JSON")
		}
		return append(bytes.Clone(u.Raw), '\n'), nil
	}
	if f == nil || newFrame(f.FrameType()) == nil {
		return nil, fmt.Errorf("wire: cannot encode frame %T", f)
	}
	body, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("wire: encode %s: %w", f.FrameType(), err)
	}
	// body is a JSON object; put the type first.
	out := make([]byte, 0, len(body)+len(f.FrameType())+12)
	out = append(out, `{"type":"`...)
	out = append(out, f.FrameType()...)
	out = append(out, '"')
	if len(body) > 2 {
		out = append(out, ',')
		out = append(out, body[1:]...)
	} else {
		out = append(out, '}')
	}
	return append(out, '\n'), nil
}

// Decode interprets one line. It never fails and never panics: a line it
// cannot interpret comes back as [*Unknown]. The line is copied.
func Decode(line []byte) Frame {
	raw := json.RawMessage(bytes.Clone(bytes.TrimRight(line, "\r\n")))
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return &Unknown{Raw: raw, Err: err}
	}
	f := newFrame(head.Type)
	if f == nil {
		return &Unknown{Type: head.Type, Raw: raw}
	}
	if err := json.Unmarshal(raw, f); err != nil {
		return &Unknown{Type: head.Type, Raw: raw, Err: err}
	}
	return f
}

// LineReader reads newline-delimited records. It copes with lines of any
// length, reads split at any byte, blank lines, and a final line with no
// newline (a peer that died mid-write).
type LineReader struct {
	r   *bufio.Reader
	max int
	buf []byte
}

// NewLineReader returns a LineReader reading from r.
func NewLineReader(r io.Reader) *LineReader {
	return &LineReader{r: bufio.NewReaderSize(r, 64<<10), max: DefaultMaxLineBytes}
}

// SetMaxLineBytes sets the longest line kept. n <= 0 restores the default.
func (lr *LineReader) SetMaxLineBytes(n int) {
	if n <= 0 {
		n = DefaultMaxLineBytes
	}
	lr.max = n
}

// Next returns the next non-blank line without its newline. The slice is
// only valid until the following call. tooLong reports that the line
// exceeded the limit and was cut to it. Next returns io.EOF once the stream
// has ended and every line, including an unterminated last one, has been
// returned; any other error is the underlying reader's, returned after the
// data read before it.
func (lr *LineReader) Next() (line []byte, tooLong bool, err error) {
	for {
		line, tooLong, err = lr.readLine()
		if len(bytes.TrimSpace(line)) > 0 {
			return line, tooLong, nil
		}
		if err != nil {
			return nil, false, err
		}
	}
}

func (lr *LineReader) readLine() (line []byte, tooLong bool, err error) {
	lr.buf = lr.buf[:0]
	for {
		chunk, rerr := lr.r.ReadSlice('\n')
		if room := lr.max - len(lr.buf); len(chunk) > room {
			tooLong = tooLong || len(bytes.TrimRight(chunk, "\r\n")) > room
			chunk = chunk[:max(room, 0)]
		}
		lr.buf = append(lr.buf, chunk...)
		if rerr == bufio.ErrBufferFull {
			continue
		}
		return bytes.TrimRight(lr.buf, "\r\n"), tooLong, rerr
	}
}

// Conn reads and writes frames on a byte stream. Read is for one goroutine;
// Write may be called from many.
type Conn struct {
	lr *LineReader
	mu sync.Mutex
	w  io.Writer
}

// NewConn returns a Conn over rw.
func NewConn(rw io.ReadWriter) *Conn {
	return &Conn{lr: NewLineReader(rw), w: rw}
}

// SetMaxFrameBytes sets the largest frame Read accepts. A larger one is
// returned as [*Unknown] with [ErrLineTooLong].
func (c *Conn) SetMaxFrameBytes(n int) { c.lr.SetMaxLineBytes(n) }

// Read returns the next frame. It returns io.EOF when the peer has closed
// the stream.
func (c *Conn) Read() (Frame, error) {
	line, tooLong, err := c.lr.Next()
	if err != nil {
		return nil, err
	}
	if tooLong {
		return &Unknown{Raw: bytes.Clone(line), Err: ErrLineTooLong}, nil
	}
	return Decode(line), nil
}

// Write sends one frame. A frame is written whole or not at all with
// respect to other Write calls.
func (c *Conn) Write(f Frame) error {
	b, err := Encode(f)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_, err = c.w.Write(b)
	return err
}

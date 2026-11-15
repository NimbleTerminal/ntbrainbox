// Copyright (c) 2026 Neomantra Corp. All rights reserved.
// SPDX-License-Identifier: AGPL-3.0-only WITH LicenseRef-NimbleTerminal-Linking-Exception OR LicenseRef-Neomantra-Commercial

package proto

import (
	"bufio"
	"bytes"
	"errors"
	"io"
)

// DefaultMaxLineBytes is the longest line a [Decoder] keeps unless told otherwise.
const DefaultMaxLineBytes = 64 << 20

// ErrLineTooLong is the Err of an [*Unknown] produced for a line longer than
// the decoder's limit. The Unknown holds the first MaxLineBytes of the line.
var ErrLineTooLong = errors.New("proto: line exceeds maximum length")

// Decoder reads newline-delimited messages from the CLI's stdout. It copes
// with lines of any length, reads split at any byte, blank lines, and a final
// line with no newline (a process that died mid-write).
type Decoder struct {
	r   *bufio.Reader
	max int
	buf []byte
}

// NewDecoder returns a Decoder reading from r.
func NewDecoder(r io.Reader) *Decoder {
	return &Decoder{r: bufio.NewReaderSize(r, 64<<10), max: DefaultMaxLineBytes}
}

// SetMaxLineBytes sets the longest line kept. Longer lines are truncated and
// reported as [*Unknown] with [ErrLineTooLong]. n <= 0 restores the default.
func (d *Decoder) SetMaxLineBytes(n int) {
	if n <= 0 {
		n = DefaultMaxLineBytes
	}
	d.max = n
}

// Next returns the next message. It returns io.EOF once the stream has ended
// and every line, including an unterminated last one, has been returned. Any
// other error is the underlying reader's and is returned after the data read
// before it.
func (d *Decoder) Next() (Message, error) {
	for {
		line, tooLong, err := d.readLine()
		if len(bytes.TrimSpace(line)) > 0 {
			if tooLong {
				return &Unknown{base: base{bytes.Clone(line)}, Err: ErrLineTooLong}, nil
			}
			return Parse(line), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

// readLine returns the next line without its newline. The slice is only valid
// until the next call.
func (d *Decoder) readLine() (line []byte, tooLong bool, err error) {
	d.buf = d.buf[:0]
	for {
		chunk, rerr := d.r.ReadSlice('\n')
		if room := d.max - len(d.buf); len(chunk) > room {
			tooLong = tooLong || len(bytes.TrimRight(chunk, "\r\n")) > room
			chunk = chunk[:max(room, 0)]
		}
		d.buf = append(d.buf, chunk...)
		if rerr == bufio.ErrBufferFull {
			continue
		}
		return bytes.TrimRight(d.buf, "\r\n"), tooLong, rerr
	}
}

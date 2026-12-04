package protocol

import (
	"bufio"
	"errors"
	"fmt"
	"io"
)

// MaxTCPLine is the longest TCP line either side accepts, newline included.
// Every MangaHub TCP message is far below it.
const MaxTCPLine = 4 << 10

// NewTCPReader returns a reader for ReadTCPLine; its buffer is the line limit.
func NewTCPReader(r io.Reader) *bufio.Reader {
	return bufio.NewReaderSize(r, MaxTCPLine)
}

// ReadTCPLine returns one '\n'-terminated line from a reader made by
// NewTCPReader. Bytes without a final newline are never returned as a
// message: TCP is a byte stream and the newline is the frame boundary. The
// returned slice is only valid until the next read.
func ReadTCPLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, fmt.Errorf("line longer than %d bytes", MaxTCPLine)
	}
	return line, err
}

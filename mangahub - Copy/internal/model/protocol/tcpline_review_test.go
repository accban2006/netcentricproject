package protocol

import (
	"io"
	"strings"
	"testing"
	"testing/iotest"
)

// N01 review (Agent 3): framing does not depend on how the stream is chunked,
// and a full-size line still fits after a shorter line was consumed.
func TestReviewReadTCPLineChunkingAndLimitAfterShortLine(t *testing.T) {
	full := strings.Repeat("x", MaxTCPLine-1) + "\n"
	input := `{"a":1}` + "\n" + full + "tail"
	for name, src := range map[string]io.Reader{
		"one write":   strings.NewReader(input),
		"byte a time": iotest.OneByteReader(strings.NewReader(input)),
		"half chunks": iotest.HalfReader(strings.NewReader(input)),
	} {
		r := NewTCPReader(src)
		for i, want := range []string{`{"a":1}` + "\n", full} {
			got, err := ReadTCPLine(r)
			if err != nil || string(got) != want {
				t.Fatalf("%s: line %d = %d bytes, %v; want %d bytes", name, i, len(got), err, len(want))
			}
		}
		if _, err := ReadTCPLine(r); err != io.EOF {
			t.Fatalf("%s: unterminated tail: err %v, want io.EOF", name, err)
		}
	}
}

// An overlong line is an error even when it arrives one byte at a time and
// even if a newline follows later.
func TestReviewReadTCPLineOverlongByteAtATime(t *testing.T) {
	r := NewTCPReader(iotest.OneByteReader(strings.NewReader(strings.Repeat("y", MaxTCPLine) + "\n")))
	if got, err := ReadTCPLine(r); err == nil {
		t.Fatalf("overlong line accepted (%d bytes)", len(got))
	}
}

package protocol

import (
	"io"
	"strings"
	"testing"
)

func TestReadTCPLineFraming(t *testing.T) {
	r := NewTCPReader(strings.NewReader(`{"a":1}` + "\n" + `{"b":2}` + "\n" + `{"c":3}`))
	for _, want := range []string{`{"a":1}` + "\n", `{"b":2}` + "\n"} {
		got, err := ReadTCPLine(r)
		if err != nil || string(got) != want {
			t.Fatalf("ReadTCPLine = %q, %v; want %q", got, err, want)
		}
	}
	// The last object has no '\n', so it is not a message.
	if got, err := ReadTCPLine(r); err != io.EOF {
		t.Fatalf("unterminated tail: got %q, %v; want io.EOF", got, err)
	}
}

func TestReadTCPLineLimit(t *testing.T) {
	fits := strings.Repeat("x", MaxTCPLine-1) + "\n"
	if got, err := ReadTCPLine(NewTCPReader(strings.NewReader(fits))); err != nil || len(got) != MaxTCPLine {
		t.Fatalf("line of exactly MaxTCPLine bytes: len %d, err %v", len(got), err)
	}
	over := strings.Repeat("x", MaxTCPLine) + "\n"
	if got, err := ReadTCPLine(NewTCPReader(strings.NewReader(over))); err == nil {
		t.Fatalf("line of MaxTCPLine+1 bytes accepted (len %d), want an error", len(got))
	}
}

package chatlog

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"mangahub/internal/model/protocol"
)

func TestRecentKeepsOrderLimitAndRoom(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "chat.db")
	l, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	for i := 1; i <= 5; i++ {
		m, err := l.Save(ctx, 7, protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", From: "alice", Text: fmt.Sprint("msg ", i)})
		if err != nil {
			t.Fatalf("Save: %v", err)
		}
		if _, err := time.Parse(time.RFC3339, m.At); err != nil {
			t.Fatalf("At %q is not RFC 3339: %v", m.At, err)
		}
	}
	if _, err := l.Save(ctx, 8, protocol.ChatMessage{Room: "spoilers", From: "bob", Text: "secret"}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	l, err = Open(path) // reopen: history survives a restart
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	t.Cleanup(func() { l.Close() })
	got, err := l.Recent(ctx, "general", 3)
	if err != nil {
		t.Fatalf("Recent: %v", err)
	}
	if len(got) != 3 || got[0].Text != "msg 3" || got[2].Text != "msg 5" || got[0].From != "alice" || got[0].Type != protocol.TypeChat {
		t.Fatalf("got %+v, want msg 3..5 from alice, oldest first", got)
	}
	empty, err := l.Recent(ctx, "nobody-here", 3)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty room: got %+v, %v", empty, err)
	}
}

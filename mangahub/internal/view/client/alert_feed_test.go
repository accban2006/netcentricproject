package client

import (
	"strings"
	"testing"
	"time"

	"mangahub/internal/model/protocol"
)

func TestAlertFeedNewestFirstAndUnreadRule(t *testing.T) {
	var f alertFeed
	now := time.Now()
	f.Add(protocol.NewChapter{MangaID: "one-piece", Title: "One Piece", Chapter: 1101}, now, false)
	s := f.Add(protocol.NewChapter{MangaID: "naruto", Chapter: 701}, now, true) // seen on screen
	if s.Title != "naruto" {
		t.Errorf("missing title falls back to manga id, got %q", s.Title)
	}
	if f.items[0].MangaID != "naruto" || f.items[1].MangaID != "one-piece" {
		t.Errorf("order = %+v, want newest first", f.items)
	}
	if f.unread != 1 || f.last != "naruto ch 701" {
		t.Errorf("unread=%d last=%q", f.unread, f.last)
	}
	f.MarkRead()
	if f.unread != 0 {
		t.Errorf("unread after MarkRead = %d", f.unread)
	}
}

func TestAlertFeedCap(t *testing.T) {
	saved := make([]savedAlert, maxAlerts+5)
	for i := range saved {
		saved[i].Chapter = i
	}
	var f alertFeed
	f.unread, f.last = 3, "old account"
	f.Load(saved)
	if len(f.items) != maxAlerts || f.unread != 0 || f.last != "" {
		t.Fatalf("Load: len=%d unread=%d last=%q", len(f.items), f.unread, f.last)
	}
	f.Add(protocol.NewChapter{MangaID: "x", Chapter: 999}, time.Now(), false)
	if len(f.items) != maxAlerts || f.items[0].Chapter != 999 || f.items[maxAlerts-1].Chapter != maxAlerts-2 {
		t.Fatalf("Add past cap: len=%d first=%d last=%d", len(f.items), f.items[0].Chapter, f.items[maxAlerts-1].Chapter)
	}
	if saved[0].Chapter != 0 {
		t.Fatal("Add must not write into the loaded slice")
	}
}

// Toggling alerts clears only its own error, not a failed history load.
func TestToggleKeepsHistoryLoadError(t *testing.T) {
	a := New("http://127.0.0.1:1", "127.0.0.1:1", "127.0.0.1:1") // never Run: no network, no event loop
	a.local, _ = tempLocal(t)
	a.username = "rhea"
	a.alerts.historyErr = "saved alerts not loaded: bad json"
	a.toggleSubscription()
	if info := a.alerts.info.GetText(true); !strings.Contains(info, "saved alerts not loaded") {
		t.Fatalf("history error wiped by toggle; info = %q", info)
	}
	if a.local.AlertsOn("rhea") {
		t.Fatal("toggle from on did not save off")
	}
}

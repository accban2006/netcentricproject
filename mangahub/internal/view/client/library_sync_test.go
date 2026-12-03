package client

import (
	"testing"

	"mangahub/internal/model/protocol"
)

func entry(id string, chapter, version int) protocol.LibraryEntry {
	return protocol.LibraryEntry{MangaID: id, Status: protocol.StatusReading, CurrentChapter: chapter, Version: version}
}

// The three sources (load, save reply, TCP event) arrive in any order; the
// newest version of each entry must win.
func TestLibrarySyncNewestVersionWins(t *testing.T) {
	var s librarySync
	s.Load([]protocol.LibraryEntry{entry("a", 1, 1), entry("b", 1, 1)})

	if i, ok := s.Apply(protocol.ProgressUpdated{MangaID: "a", Chapter: 9, Status: protocol.StatusReading, Version: 3}); i != 0 || !ok {
		t.Fatalf("newer event: row %d ok %v, want 0 true", i, ok)
	}
	if _, ok := s.Apply(protocol.ProgressUpdated{MangaID: "a", Chapter: 5, Version: 2}); ok {
		t.Fatal("older event was applied")
	}
	if _, ok := s.Accept(entry("a", 4, 3)); ok {
		t.Fatal("save reply with the same version was applied")
	}
	// A reload that started before the event must not roll it back.
	s.Load([]protocol.LibraryEntry{entry("a", 1, 1), entry("b", 2, 2)})
	if got := s.items[0]; got.CurrentChapter != 9 || got.Version != 3 {
		t.Fatalf("after stale reload a = ch %d v%d, want ch 9 v3", got.CurrentChapter, got.Version)
	}
	if got := s.items[1]; got.Version != 2 {
		t.Fatalf("newer reload row b v%d, want v2", got.Version)
	}
	if i, ok := s.Accept(entry("b", 7, 3)); i != 1 || !ok || s.items[1].CurrentChapter != 7 {
		t.Fatalf("newer save reply: row %d ok %v item %+v", i, ok, s.items[1])
	}
}

// An event for a manga this session has not loaded asks for a reload.
func TestLibrarySyncUnknownMangaAsksReload(t *testing.T) {
	var s librarySync
	s.Load([]protocol.LibraryEntry{entry("a", 1, 1)})
	if i, ok := s.Apply(protocol.ProgressUpdated{MangaID: "new", Version: 1}); i != -1 || ok {
		t.Fatalf("unknown manga: row %d ok %v, want -1 false", i, ok)
	}
	if i, ok := s.Accept(entry("new", 1, 1)); i != -1 || ok {
		t.Fatalf("unknown save reply: row %d ok %v, want -1 false", i, ok)
	}
	if i := s.SetTotal("new", 10); i != -1 {
		t.Fatalf("SetTotal unknown: row %d, want -1", i)
	}
	if i := s.SetTotal("a", 10); i != 0 || s.items[0].TotalChapters != 10 {
		t.Fatalf("SetTotal a: row %d total %d", i, s.items[0].TotalChapters)
	}
}

// BUG-LIB-1: the selection follows the manga, not the row, across a reload
// that inserts a row above it.
func TestLibrarySyncSelectionFollowsManga(t *testing.T) {
	var s librarySync
	if _, ok := s.Selected(); ok {
		t.Fatal("empty library has a selection")
	}
	s.Load([]protocol.LibraryEntry{entry("one", 1, 1), entry("two", 1, 1)})
	s.Select(1)
	s.Select(5) // out of range: ignored
	if row := s.Load([]protocol.LibraryEntry{entry("new", 1, 1), entry("one", 1, 1), entry("two", 1, 1)}); row != 2 {
		t.Fatalf("selected row after reload %d, want 2", row)
	}
	if e, ok := s.Selected(); !ok || e.MangaID != "two" {
		t.Fatalf("selected %q ok %v, want two", e.MangaID, ok)
	}
}

package client

import (
	"slices"

	"mangahub/internal/model/protocol"
)

// librarySync holds the My Library entries and the selected manga. HTTP
// loads, HTTP save replies and TCP events all merge here by version, so the
// newest version of each entry wins whatever order they arrive in. The
// selection is kept by manga ID, so a reload that reorders rows does not move
// an open Update Chapter form to another manga (BUG-LIB-1). The tview widgets
// only render from it. It belongs to the UI goroutine.
type librarySync struct {
	items    []protocol.LibraryEntry
	selected string // manga ID
}

func (s *librarySync) indexOf(mangaID string) int {
	return slices.IndexFunc(s.items, func(e protocol.LibraryEntry) bool { return e.MangaID == mangaID })
}

// Load replaces the entries with an HTTP reply, keeping any current entry
// that is newer than the reply's. It returns the row of the selected manga,
// or 0 if it is gone.
func (s *librarySync) Load(items []protocol.LibraryEntry) int {
	for i, e := range items {
		if j := s.indexOf(e.MangaID); j >= 0 && s.items[j].Version > e.Version {
			items[i] = s.items[j]
		}
	}
	s.items = items
	return max(s.indexOf(s.selected), 0)
}

// Accept stores an entry from a save reply. It returns the entry's row and
// whether it changed; an entry no newer than the current one is ignored.
func (s *librarySync) Accept(e protocol.LibraryEntry) (int, bool) {
	i := s.indexOf(e.MangaID)
	if i < 0 || e.Version <= s.items[i].Version {
		return i, false
	}
	s.items[i] = e
	return i, true
}

// Apply merges a TCP progress event. A row of -1 means the manga is not
// loaded yet (added in another session), so the caller should reload.
func (s *librarySync) Apply(ev protocol.ProgressUpdated) (int, bool) {
	i := s.indexOf(ev.MangaID)
	if i < 0 {
		return i, false
	}
	e := s.items[i]
	e.CurrentChapter, e.Status, e.Version, e.UpdatedAt = ev.Chapter, ev.Status, ev.Version, ev.UpdatedAt
	return s.Accept(e)
}

// SetTotal records a new total_chapters from a UDP new_chapter alert. It
// returns the row, or -1 if the manga is not in the library.
func (s *librarySync) SetTotal(mangaID string, total int) int {
	i := s.indexOf(mangaID)
	if i >= 0 {
		s.items[i].TotalChapters = total
	}
	return i
}

// Select marks row i as selected; rows out of range are ignored.
func (s *librarySync) Select(i int) {
	if i >= 0 && i < len(s.items) {
		s.selected = s.items[i].MangaID
	}
}

// Selected returns the selected entry, if it is loaded.
func (s *librarySync) Selected() (protocol.LibraryEntry, bool) {
	i := s.indexOf(s.selected)
	if i < 0 {
		return protocol.LibraryEntry{}, false
	}
	return s.items[i], true
}

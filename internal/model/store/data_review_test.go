package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

// Review (s4-data): the version and the UNIQUE rule must hold across a
// restart, an update must never create a row, and backend.db must not hold
// the catalog's manga table (PDF p.5, section 5).
func TestReviewDataRulesSurviveReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backend.db")
	ctx := context.Background()
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	alice, err := s.CreateUser(ctx, "alice", "h")
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}
	bob, err := s.CreateUser(ctx, "bob", "h")
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	if _, err := s.AddToLibrary(ctx, alice, "naruto", "reading"); err != nil {
		t.Fatalf("AddToLibrary: %v", err)
	}
	if _, err := s.UpdateProgress(ctx, alice, "naruto", 10, ""); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()

	// Version continues from the stored value, it does not restart at 1.
	e, err := s.UpdateProgress(ctx, alice, "naruto", 3, "")
	if err != nil {
		t.Fatalf("UpdateProgress after reopen: %v", err)
	}
	if e.Version != 3 || e.CurrentChapter != 3 {
		t.Fatalf("after reopen got %+v, want version 3 chapter 3 (lower chapter still raises version)", e)
	}

	if _, err := s.AddToLibrary(ctx, alice, "naruto", "completed"); !errors.Is(err, ErrAlreadyInLibrary) {
		t.Fatalf("duplicate add after reopen: err = %v, want ErrAlreadyInLibrary", err)
	}

	// Updating a manga that is not in your library is not an upsert.
	if _, err := s.UpdateProgress(ctx, bob, "naruto", 1, "reading"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob updates missing row: err = %v, want ErrNotFound", err)
	}
	lib, err := s.Library(ctx, bob)
	if err != nil {
		t.Fatalf("Library bob: %v", err)
	}
	if len(lib) != 0 {
		t.Fatalf("bob library = %+v, want empty", lib)
	}

	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'manga'`).Scan(&n); err != nil {
		t.Fatalf("sqlite_master: %v", err)
	}
	if n != 0 {
		t.Fatalf("backend.db has a manga table; manga belongs to catalog.db")
	}
}

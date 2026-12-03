package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

// columns returns the column names of table, so tests can check the PDF's
// minimum fields (PDF p.5, section 5) without restating the CREATE TABLE.
func columns(t *testing.T, db *sql.DB, table string) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		t.Fatalf("table_info %s: %v", table, err)
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan column of %s: %v", table, err)
		}
		cols[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	return cols
}

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSchemaHasMinimumFields(t *testing.T) {
	s := openTemp(t)
	want := map[string][]string{
		"users":        {"id", "username", "password_hash", "created_at"},
		"user_library": {"user_id", "manga_id", "status", "current_chapter", "updated_at", "version"},
	}
	for table, fields := range want {
		cols := columns(t, s.db, table)
		for _, f := range fields {
			if !cols[f] {
				t.Errorf("%s has no column %q (has %v)", table, f, cols)
			}
		}
	}
}

func TestVersionIncreasesPerRecord(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	alice, err := s.CreateUser(ctx, "alice", "h")
	if err != nil {
		t.Fatalf("CreateUser alice: %v", err)
	}
	bob, err := s.CreateUser(ctx, "bob", "h")
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	for _, add := range []struct {
		user  int64
		manga string
	}{{alice, "one-piece"}, {alice, "naruto"}, {bob, "one-piece"}} {
		e, err := s.AddToLibrary(ctx, add.user, add.manga, "reading")
		if err != nil {
			t.Fatalf("AddToLibrary %d %s: %v", add.user, add.manga, err)
		}
		if e.Version != 1 || e.CurrentChapter != 0 {
			t.Fatalf("new row %+v, want version 1 chapter 0", e)
		}
	}

	// Saving the same chapter again is still a new committed change, so it gets a new version.
	for i, ch := range []int{5, 5, 3} {
		e, err := s.UpdateProgress(ctx, alice, "one-piece", ch, "")
		if err != nil {
			t.Fatalf("UpdateProgress #%d: %v", i, err)
		}
		if e.Version != i+2 || e.CurrentChapter != ch || e.Status != "reading" {
			t.Fatalf("update #%d got %+v, want version %d chapter %d status reading", i, e, i+2, ch)
		}
	}

	// Other records keep their own version.
	if got := versionOf(t, s, alice, "naruto"); got != 1 {
		t.Errorf("alice/naruto version = %d, want 1", got)
	}
	if got := versionOf(t, s, bob, "one-piece"); got != 1 {
		t.Errorf("bob/one-piece version = %d, want 1", got)
	}

	// Bob cannot reach alice's row: the WHERE uses the user ID, not just the manga ID.
	if _, err := s.UpdateProgress(ctx, bob, "naruto", 9, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob updates alice-only manga: err = %v, want ErrNotFound", err)
	}
	if got := versionOf(t, s, alice, "naruto"); got != 1 {
		t.Errorf("alice/naruto version after bob's attempt = %d, want 1", got)
	}
}

func TestDuplicateLibraryEntryKeepsOriginal(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	u, err := s.CreateUser(ctx, "alice", "h")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := s.AddToLibrary(ctx, u, "one-piece", "reading"); err != nil {
		t.Fatalf("AddToLibrary: %v", err)
	}
	if _, err := s.UpdateProgress(ctx, u, "one-piece", 7, ""); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	if _, err := s.AddToLibrary(ctx, u, "one-piece", "completed"); !errors.Is(err, ErrAlreadyInLibrary) {
		t.Fatalf("second add: err = %v, want ErrAlreadyInLibrary", err)
	}
	lib, err := s.Library(ctx, u)
	if err != nil {
		t.Fatalf("Library: %v", err)
	}
	if len(lib) != 1 || lib[0].Status != "reading" || lib[0].CurrentChapter != 7 || lib[0].Version != 2 {
		t.Fatalf("library after duplicate add = %+v, want one untouched row (reading, 7, v2)", lib)
	}
}

func TestQueriesTreatInputAsData(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	const name = `x'); DROP TABLE users; --`
	const manga = `a' OR '1'='1`
	u, err := s.CreateUser(ctx, name, "h")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	got, err := s.UserByUsername(ctx, name)
	if err != nil || got.ID != u {
		t.Fatalf("UserByUsername = %+v, %v; want id %d", got, err, u)
	}
	other, err := s.CreateUser(ctx, "bob", "h")
	if err != nil {
		t.Fatalf("CreateUser bob: %v", err)
	}
	if _, err := s.AddToLibrary(ctx, other, "naruto", "reading"); err != nil {
		t.Fatalf("AddToLibrary bob: %v", err)
	}
	if _, err := s.AddToLibrary(ctx, u, manga, "reading"); err != nil {
		t.Fatalf("AddToLibrary: %v", err)
	}
	// If the ID were spliced into SQL, "OR '1'='1'" would match every row.
	if _, err := s.UpdateProgress(ctx, u, manga, 4, ""); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	if v := versionOf(t, s, other, "naruto"); v != 1 {
		t.Fatalf("bob/naruto version = %d, want 1 (untouched)", v)
	}
	lib, err := s.Library(ctx, u)
	if err != nil {
		t.Fatalf("Library: %v", err)
	}
	if len(lib) != 1 || lib[0].MangaID != manga || lib[0].CurrentChapter != 4 {
		t.Fatalf("library = %+v, want the one literal row at chapter 4", lib)
	}
	if _, err := s.UserByUsername(ctx, "bob"); err != nil {
		t.Fatalf("users table damaged: %v", err)
	}
}

func versionOf(t *testing.T, s *Store, user int64, manga string) int {
	t.Helper()
	var v int
	err := s.db.QueryRow(`SELECT version FROM user_library WHERE user_id = ? AND manga_id = ?`, user, manga).Scan(&v)
	if err != nil {
		t.Fatalf("version of %d/%s: %v", user, manga, err)
	}
	return v
}

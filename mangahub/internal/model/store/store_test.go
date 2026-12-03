package store

import (
	"context"
	"path/filepath"
	"testing"
)

func TestDataSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backend.db")
	ctx := context.Background()

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO users (username, password_hash) VALUES ('alice', 'x')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO user_library (user_id, manga_id, status) VALUES (1, 'one-piece', 'reading')`); err != nil {
		t.Fatalf("insert library: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s.Close()
	var status string
	var version int
	err = s.db.QueryRowContext(ctx,
		`SELECT l.status, l.version FROM user_library l JOIN users u ON u.id = l.user_id WHERE u.username = 'alice'`).
		Scan(&status, &version)
	if err != nil {
		t.Fatalf("query after reopen: %v", err)
	}
	if status != "reading" || version != 1 {
		t.Fatalf("got status=%q version=%d, want reading/1", status, version)
	}
}

func TestSchemaRejectsInvalidRows(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close()
	ctx := context.Background()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO users (username, password_hash) VALUES ('alice', 'x')`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO user_library (user_id, manga_id, status) VALUES (1, 'naruto', 'reading')`); err != nil {
		t.Fatalf("insert valid library row: %v", err)
	}

	bad := map[string]string{
		"duplicate username":     `INSERT INTO users (username, password_hash) VALUES ('alice', 'y')`,
		"unknown status":         `INSERT INTO user_library (user_id, manga_id, status) VALUES (1, 'bleach', 'dropped')`,
		"negative chapter":       `INSERT INTO user_library (user_id, manga_id, status, current_chapter) VALUES (1, 'bleach', 'reading', -1)`,
		"duplicate (user,manga)": `INSERT INTO user_library (user_id, manga_id, status) VALUES (1, 'naruto', 'completed')`,
		"unknown user (FK)":      `INSERT INTO user_library (user_id, manga_id, status) VALUES (99, 'bleach', 'reading')`,
	}
	for name, q := range bad {
		if _, err := s.db.ExecContext(ctx, q); err == nil {
			t.Errorf("%s: insert succeeded, want constraint error", name)
		}
	}
}

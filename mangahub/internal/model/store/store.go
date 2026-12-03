// Package store owns the server SQLite database (users, user_library).
// The manga catalog lives in a separate database owned by the catalog service.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"modernc.org/sqlite" // also registers the "sqlite" database/sql driver
	sqlite3 "modernc.org/sqlite/lib"

	"mangahub/internal/model/protocol"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (
	id            INTEGER PRIMARY KEY AUTOINCREMENT,
	username      TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	created_at    TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE IF NOT EXISTS user_library (
	user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	manga_id        TEXT    NOT NULL,
	status          TEXT    NOT NULL CHECK (status IN ('plan_to_read', 'reading', 'completed')),
	current_chapter INTEGER NOT NULL DEFAULT 0 CHECK (current_chapter >= 0),
	updated_at      TEXT    NOT NULL DEFAULT CURRENT_TIMESTAMP,
	version         INTEGER NOT NULL DEFAULT 1,
	UNIQUE (user_id, manga_id)
);`

type Store struct {
	db *sql.DB
}

// Open opens (or creates) the server database and ensures the schema exists.
func Open(path string) (*Store, error) {
	// foreign_keys is per connection in SQLite, so it goes in the DSN, not a one-off Exec.
	db, err := sql.Open("sqlite", path+"?_pragma=foreign_keys(1)")
	if err != nil {
		return nil, fmt.Errorf("open server db %q: %w", path, err)
	}
	// shortcut: one connection serializes all SQL so SQLite never returns SQLITE_BUSY; raise with WAL + busy_timeout if write load grows.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), schema); err != nil {
		return nil, fmt.Errorf("create server schema in %q: %w", path, closeAfter(db, err))
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

var (
	ErrUsernameTaken = errors.New("username already taken")
	ErrNotFound      = errors.New("not found")
)

type User struct {
	ID           int64
	Username     string
	PasswordHash string
}

// CreateUser inserts a user and returns its ID, or ErrUsernameTaken.
// ON CONFLICT makes the uniqueness check atomic even with concurrent registers.
func (s *Store) CreateUser(ctx context.Context, username, passwordHash string) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (username, password_hash) VALUES (?, ?) ON CONFLICT(username) DO NOTHING`,
		username, passwordHash)
	if err != nil {
		return 0, fmt.Errorf("create user %q: %w", username, err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return 0, fmt.Errorf("create user %q: %w", username, err)
	} else if n == 0 {
		return 0, ErrUsernameTaken
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("create user %q: %w", username, err)
	}
	return id, nil
}

// UserByUsername returns the user or ErrNotFound.
func (s *Store) UserByUsername(ctx context.Context, username string) (User, error) {
	u := User{Username: username}
	err := s.db.QueryRowContext(ctx,
		`SELECT id, password_hash FROM users WHERE username = ?`, username).Scan(&u.ID, &u.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("get user %q: %w", username, err)
	}
	return u, nil
}

// UserExists reports whether a user row with id exists.
func (s *Store) UserExists(ctx context.Context, id int64) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check user %d: %w", id, err)
	}
	return true, nil
}

var (
	ErrAlreadyInLibrary = errors.New("manga already in library")
	// ErrUnknownUser: a validly signed JWT whose user row is gone (backend.db wiped, JWT_SECRET kept).
	ErrUnknownUser = errors.New("user does not exist")
)

const entryColumns = `manga_id, status, current_chapter, updated_at, version`

func scanEntry(row interface{ Scan(...any) error }) (protocol.LibraryEntry, error) {
	var e protocol.LibraryEntry
	err := row.Scan(&e.MangaID, &e.Status, &e.CurrentChapter, &e.UpdatedAt, &e.Version)
	return e, err
}

// AddToLibrary adds mangaID to userID's library at chapter 0 and returns the
// new row, or ErrAlreadyInLibrary. The status CHECK constraint rejects
// unknown statuses.
func (s *Store) AddToLibrary(ctx context.Context, userID int64, mangaID, status string) (protocol.LibraryEntry, error) {
	e, err := scanEntry(s.db.QueryRowContext(ctx,
		`INSERT INTO user_library (user_id, manga_id, status) VALUES (?, ?, ?)
		 ON CONFLICT(user_id, manga_id) DO NOTHING RETURNING `+entryColumns, userID, mangaID, status))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrAlreadyInLibrary
	}
	if se := (*sqlite.Error)(nil); errors.As(err, &se) && se.Code() == sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY {
		return e, ErrUnknownUser
	}
	if err != nil {
		return e, fmt.Errorf("add %q to library of user %d: %w", mangaID, userID, err)
	}
	return e, nil
}

// UpdateProgress sets the chapter (and the status, unless it is empty) of
// userID's entry and bumps its version in the same statement, so every
// committed change has a distinct, increasing version. It returns
// ErrNotFound when the entry is not in userID's library.
func (s *Store) UpdateProgress(ctx context.Context, userID int64, mangaID string, chapter int, status string) (protocol.LibraryEntry, error) {
	e, err := scanEntry(s.db.QueryRowContext(ctx,
		`UPDATE user_library
		 SET current_chapter = ?, status = COALESCE(NULLIF(?, ''), status),
		     updated_at = CURRENT_TIMESTAMP, version = version + 1
		 WHERE user_id = ? AND manga_id = ?
		 RETURNING `+entryColumns, chapter, status, userID, mangaID))
	if errors.Is(err, sql.ErrNoRows) {
		return e, ErrNotFound
	}
	if err != nil {
		return e, fmt.Errorf("update progress of %q for user %d: %w", mangaID, userID, err)
	}
	return e, nil
}

// Library returns only the rows owned by userID, newest first.
func (s *Store) Library(ctx context.Context, userID int64) ([]protocol.LibraryEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+entryColumns+` FROM user_library WHERE user_id = ? ORDER BY updated_at DESC, manga_id`, userID)
	if err != nil {
		return nil, fmt.Errorf("library of user %d: %w", userID, err)
	}
	defer rows.Close()
	entries := []protocol.LibraryEntry{} // empty JSON array, not null, when the library is empty
	for rows.Next() {
		e, err := scanEntry(rows)
		if err != nil {
			return nil, fmt.Errorf("library of user %d: %w", userID, err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("library of user %d: %w", userID, err)
	}
	return entries, nil
}

// closeAfter closes db after a failed setup step and keeps both errors.
func closeAfter(db *sql.DB, err error) error {
	if cerr := db.Close(); cerr != nil {
		return fmt.Errorf("%w (close: %v)", err, cerr)
	}
	return err
}

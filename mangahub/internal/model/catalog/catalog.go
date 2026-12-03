// Package catalog is the model of the Manga Catalog Service: it owns
// catalog.db (schema, seed, queries). controller/catalogrpc serves it over gRPC.
package catalog

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"mangahub/gen/catalogpb"
)

const schema = `
CREATE TABLE IF NOT EXISTS manga (
	id             TEXT PRIMARY KEY,
	title          TEXT    NOT NULL,
	author         TEXT    NOT NULL,
	genres         TEXT    NOT NULL DEFAULT '',
	status         TEXT    NOT NULL,
	total_chapters INTEGER NOT NULL CHECK (total_chapters >= 0),
	description    TEXT    NOT NULL DEFAULT ''
);`

// OpenDB opens (or creates) the catalog database and ensures the schema exists.
func OpenDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open catalog db %q: %w", path, err)
	}
	// shortcut: one connection serializes all SQL so SQLite never returns SQLITE_BUSY; raise with WAL + busy_timeout if write load grows.
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), schema); err != nil {
		if cerr := db.Close(); cerr != nil {
			err = fmt.Errorf("%w (close: %v)", err, cerr)
		}
		return nil, fmt.Errorf("create catalog schema in %q: %w", path, err)
	}
	return db, nil
}

type seedManga struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Author        string   `json:"author"`
	Genres        []string `json:"genres"`
	Status        string   `json:"status"`
	TotalChapters int      `json:"total_chapters"`
	Description   string   `json:"description"`
}

// Seed imports the JSON seed file only when the manga table is empty, so a
// restart never overwrites chapter counts changed through UpdateChapters.
// It returns how many rows were inserted.
func Seed(ctx context.Context, db *sql.DB, path string) (int, error) {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM manga`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count manga: %w", err)
	}
	if n > 0 {
		return 0, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("read seed: %w", err)
	}
	var items []seedManga
	if err := json.Unmarshal(raw, &items); err != nil {
		return 0, fmt.Errorf("parse seed %q: %w", path, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("seed begin: %w", err)
	}
	defer tx.Rollback() // undoes a partial seed; returns ErrTxDone (harmless) after Commit
	for _, m := range items {
		_, err := tx.ExecContext(ctx, `INSERT INTO manga (id, title, author, genres, status, total_chapters, description)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			m.ID, m.Title, m.Author, strings.Join(m.Genres, ","), m.Status, m.TotalChapters, m.Description)
		if err != nil {
			return 0, fmt.Errorf("seed manga %q: %w", m.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("seed commit: %w", err)
	}
	return len(items), nil
}

// ErrNotFound means no manga has the requested id.
var ErrNotFound = errors.New("manga not found")

// ErrNotIncreased means UpdateChapters changed nothing: the manga is missing
// or its total_chapters is already equal or higher.
var ErrNotIncreased = errors.New("total_chapters not increased")

const selectManga = `SELECT id, title, author, genres, status, total_chapters, description FROM manga`

func scanManga(row interface{ Scan(...any) error }) (*catalogpb.Manga, error) {
	var m catalogpb.Manga
	var genres string
	if err := row.Scan(&m.Id, &m.Title, &m.Author, &genres, &m.Status, &m.TotalChapters, &m.Description); err != nil {
		return nil, err
	}
	if genres != "" {
		m.Genres = strings.Split(genres, ",")
	}
	return &m, nil
}

// Search matches any part of the title, but author, genres and status only as
// whole words, ignoring ASCII case; an empty query lists the whole catalog.
func Search(ctx context.Context, db *sql.DB, q string) ([]*catalogpb.Manga, error) {
	// Partial text like "ch" hits many author names, so only titles match fragments.
	// instr instead of LIKE so '%' and '_' in the query are matched literally.
	rows, err := db.QueryContext(ctx, selectManga+` WHERE instr(lower(title), lower(?)) > 0
		OR instr(' ' || lower(author || ' ' || replace(genres, ',', ' ') || ' ' || status) || ' ', ' ' || lower(?) || ' ') > 0
		ORDER BY title`, q, q)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()
	var out []*catalogpb.Manga
	for rows.Next() {
		m, err := scanManga(rows)
		if err != nil {
			return nil, fmt.Errorf("search scan: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search rows: %w", err)
	}
	return out, nil
}

// Get returns one manga, or ErrNotFound.
func Get(ctx context.Context, db *sql.DB, id string) (*catalogpb.Manga, error) {
	m, err := scanManga(db.QueryRowContext(ctx, selectManga+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get manga: %w", err)
	}
	return m, nil
}

// UpdateChapters raises total_chapters only when total is higher than the
// current count; otherwise it returns ErrNotIncreased.
func UpdateChapters(ctx context.Context, db *sql.DB, id string, total int32) (*catalogpb.Manga, error) {
	// The condition in the UPDATE makes check-and-set atomic, so two releases cannot both win with a lower count.
	m, err := scanManga(db.QueryRowContext(ctx, `UPDATE manga SET total_chapters = ? WHERE id = ? AND total_chapters < ?
		RETURNING id, title, author, genres, status, total_chapters, description`, total, id, total))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotIncreased
	}
	if err != nil {
		return nil, fmt.Errorf("update chapters: %w", err)
	}
	return m, nil
}

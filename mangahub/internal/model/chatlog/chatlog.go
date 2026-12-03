// Package chatlog keeps the discussion history in its own SQLite database
// (chat.db), separate from backend.db: every chat message, who sent it, in
// which room and when.
package chatlog

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"mangahub/internal/model/protocol"
)

const schema = `
CREATE TABLE IF NOT EXISTS chat_messages (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	room       TEXT    NOT NULL,
	user_id    INTEGER NOT NULL,
	username   TEXT    NOT NULL,
	text       TEXT    NOT NULL,
	created_at TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS chat_messages_room ON chat_messages (room, id);`

type Log struct {
	db *sql.DB
}

// Open opens (or creates) the chat database and ensures the schema exists.
func Open(path string) (*Log, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("open chat db %q: %w", path, err)
	}
	db.SetMaxOpenConns(1) // same reason as store.Open: no SQLITE_BUSY
	if _, err := db.ExecContext(context.Background(), schema); err != nil {
		if cerr := db.Close(); cerr != nil {
			err = fmt.Errorf("%w (close: %v)", err, cerr)
		}
		return nil, fmt.Errorf("create chat schema in %q: %w", path, err)
	}
	return &Log{db: db}, nil
}

func (l *Log) Close() error {
	return l.db.Close()
}

// Save stores one chat message and returns it with At set (RFC 3339, UTC).
func (l *Log) Save(ctx context.Context, userID int64, m protocol.ChatMessage) (protocol.ChatMessage, error) {
	m.At = time.Now().UTC().Format(time.RFC3339)
	if _, err := l.db.ExecContext(ctx,
		`INSERT INTO chat_messages (room, user_id, username, text, created_at) VALUES (?, ?, ?, ?, ?)`,
		m.Room, userID, m.From, m.Text, m.At); err != nil {
		return m, fmt.Errorf("save chat of user %d in %q: %w", userID, m.Room, err)
	}
	return m, nil
}

// Recent returns the last n messages of room, oldest first.
func (l *Log) Recent(ctx context.Context, room string, n int) ([]protocol.ChatMessage, error) {
	rows, err := l.db.QueryContext(ctx,
		`SELECT username, text, created_at FROM chat_messages WHERE room = ? ORDER BY id DESC LIMIT ?`, room, n)
	if err != nil {
		return nil, fmt.Errorf("history of %q: %w", room, err)
	}
	defer rows.Close()
	var msgs []protocol.ChatMessage
	for rows.Next() {
		m := protocol.ChatMessage{Type: protocol.TypeChat, Room: room}
		if err := rows.Scan(&m.From, &m.Text, &m.At); err != nil {
			return nil, fmt.Errorf("history of %q: %w", room, err)
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("history of %q: %w", room, err)
	}
	slices.Reverse(msgs)
	return msgs, nil
}

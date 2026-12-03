package auth

import (
	"context"
	"errors"
	"testing"
	"time"
)

// IO-J02n: a validly signed token is accepted only while
// its user exists. TCP auth and UDP subscribe go through Parse, so they reject
// it too; a failed lookup is reported as a lookup failure, not a bad token.
func TestParseRequiresExistingUser(t *testing.T) {
	var lookupErr error
	users := map[int64]bool{7: true}
	tk := NewTokens(reviewSecret, time.Hour, func(_ context.Context, id int64) (bool, error) { return users[id], lookupErr })
	tok, err := tk.Issue(7, "alice")
	if err != nil {
		t.Fatal(err)
	}

	if id, err := tk.Parse(tok); err != nil || id != 7 {
		t.Fatalf("existing user: id=%d err=%v", id, err)
	}
	delete(users, 7)
	if _, err := tk.Parse(tok); !errors.Is(err, ErrUnknownUser) {
		t.Fatalf("deleted user: err=%v, want ErrUnknownUser", err)
	}
	lookupErr = errors.New("disk I/O error")
	if _, err := tk.Parse(tok); !errors.Is(err, errUserLookup) || errors.Is(err, ErrUnknownUser) {
		t.Fatalf("lookup failure: err=%v, want errUserLookup", err)
	}
}

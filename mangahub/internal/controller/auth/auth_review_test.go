package auth

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const reviewSecret = "review-secret-0123456789"

// An invalid dummy hash would make bcrypt fail fast for unknown users and
// leak which usernames exist through response time.
func TestReviewDummyHashIsRealBcryptAtDefaultCost(t *testing.T) {
	cost, err := bcrypt.Cost([]byte(dummyHash))
	if err != nil || cost != bcrypt.DefaultCost {
		t.Fatalf("dummyHash cost=%d err=%v, want cost %d", cost, err, bcrypt.DefaultCost)
	}
	h, err := HashPassword("secret123")
	if err != nil {
		t.Fatal(err)
	}
	if CheckPassword("", "secret123") || CheckPassword(h, "wrong-pass") || !CheckPassword(h, "secret123") {
		t.Fatal("CheckPassword gave a wrong answer")
	}
}

func TestReviewValidateCredentialsEdges(t *testing.T) {
	cases := []struct {
		name, user, pass string
		ok               bool
	}{
		{"min lengths", "abc", "123456", true},
		{"max lengths", strings.Repeat("a", 32), strings.Repeat("p", 72), true},
		{"username 33", strings.Repeat("a", 33), "secret123", false},
		{"unicode username", "ålice", "secret123", false},
		{"leading space", " alice", "secret123", false},
		{"trailing newline", "alice\n", "secret123", false},
		{"sql meta chars", "a'; DROP TABLE users;--", "secret123", false},
		{"6 multibyte runes (18 bytes)", "alice", "ééééé€", true},
		{"25 x 3-byte runes = 75 bytes", "alice", strings.Repeat("€", 25), false},
		{"5 chars", "alice", "12345", false},
	}
	for _, c := range cases {
		if err := ValidateCredentials(c.user, c.pass); (err == nil) != c.ok {
			t.Errorf("%s: err=%v, want ok=%v", c.name, err, c.ok)
		}
	}
}

func TestReviewParseRejectsForgedTokens(t *testing.T) {
	tk := NewTokens(reviewSecret, time.Hour, anyUser)
	exp := time.Now().Add(time.Hour).Unix()
	sign := func(m jwt.SigningMethod, c jwt.MapClaims) string {
		s, err := jwt.NewWithClaims(m, c).SignedString([]byte(reviewSecret))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	cases := map[string]string{
		"HS512 with same secret": sign(jwt.SigningMethodHS512, jwt.MapClaims{"sub": "1", "exp": exp}),
		"no exp":                 sign(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "1"}),
		"sub 0":                  sign(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "0", "exp": exp}),
		"sub negative":           sign(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "-5", "exp": exp}),
		"sub not a number":       sign(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "alice", "exp": exp}),
		"no sub":                 sign(jwt.SigningMethodHS256, jwt.MapClaims{"exp": exp}),
		"nbf in future":          sign(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "1", "exp": exp, "nbf": exp}),
	}
	for name, tok := range cases {
		if id, err := tk.Parse(tok); err == nil {
			t.Errorf("%s: accepted with id %d", name, id)
		}
	}
	good, err := tk.Issue(42, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := tk.Parse(good); err != nil || id != 42 {
		t.Fatalf("valid token: id=%d err=%v", id, err)
	}
}

// anyUser is the user lookup for tests that do not exercise the deleted-user check.
func anyUser(context.Context, int64) (bool, error) { return true, nil }

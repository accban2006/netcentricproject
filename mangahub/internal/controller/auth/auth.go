// Package auth hashes passwords, issues and verifies JWTs, and provides the
// Gin middleware that puts the verified user ID into the request context.
package auth

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"
)

const (
	minUsername = 3
	maxUsername = 32
	minPassword = 6
	maxPassword = 72 // bcrypt ignores bytes after 72, so longer passwords are rejected
	userIDKey   = "auth.userID"
	usernameKey = "auth.username"
)

// ValidateCredentials checks register/login input. Usernames are 3-32 ASCII
// letters, digits or underscores; passwords are 6-72 bytes.
func ValidateCredentials(username, password string) error {
	if len(username) < minUsername || len(username) > maxUsername {
		return fmt.Errorf("username must be %d-%d characters", minUsername, maxUsername)
	}
	for _, r := range username {
		if !(r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return errors.New("username may contain only letters, digits and underscore")
		}
	}
	if utf8.RuneCountInString(password) < minPassword || len(password) > maxPassword {
		return fmt.Errorf("password must be %d-%d characters (at most %d bytes)", minPassword, maxPassword, maxPassword)
	}
	return nil
}

func HashPassword(password string) (string, error) {
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("hash password: %w", err)
	}
	return string(h), nil
}

// dummyHash lets a login for an unknown user cost the same bcrypt time as a
// wrong password, so response time does not reveal which usernames exist.
const dummyHash = "$2a$10$1xSII8LqLDte2Hv5ahslie8svlYWEAyJQ0bres57spj4S6gvenj9C"

// CheckPassword reports whether password matches hash. An empty hash (unknown
// user) still runs bcrypt and returns false.
func CheckPassword(hash, password string) bool {
	match := bcrypt.CompareHashAndPassword([]byte(cmp.Or(hash, dummyHash)), []byte(password)) == nil
	return match && hash != ""
}

// Tokens issues and verifies HS256 JWTs whose subject is the user ID.
type Tokens struct {
	secret     []byte
	ttl        time.Duration
	userExists func(ctx context.Context, id int64) (bool, error)
}

// ErrUnknownUser: the token is validly signed but its user no longer exists
// (backend.db wiped while JWT_SECRET was kept).
var ErrUnknownUser = errors.New("token user does not exist")

// errUserLookup marks a failed user lookup, which is a server fault, not a bad token.
var errUserLookup = errors.New("user lookup failed")

// NewTokens makes every Parse also check, through userExists, that the
// token's subject still exists. userExists must not be nil.
func NewTokens(secret string, ttl time.Duration, userExists func(ctx context.Context, id int64) (bool, error)) *Tokens {
	if userExists == nil {
		panic("auth.NewTokens: userExists is nil")
	}
	return &Tokens{secret: []byte(secret), ttl: ttl, userExists: userExists}
}

type claims struct {
	Username string `json:"username"`
	jwt.RegisteredClaims
}

func (t *Tokens) Issue(userID int64, username string) (string, error) {
	now := time.Now()
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{
		Username: username,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   strconv.FormatInt(userID, 10),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(t.ttl)),
		},
	})
	s, err := tok.SignedString(t.secret)
	if err != nil {
		return "", fmt.Errorf("sign token: %w", err)
	}
	return s, nil
}

// Parse verifies signature, algorithm and expiry and returns the user ID.
// TCP and UDP auth reuse it.
func (t *Tokens) Parse(token string) (int64, error) {
	id, _, err := t.ParseUser(token)
	return id, err
}

// ParseUser is Parse that also returns the username claim, which chat uses as
// the sender name.
func (t *Tokens) ParseUser(token string) (int64, string, error) {
	var c claims
	_, err := jwt.ParseWithClaims(token, &c, func(*jwt.Token) (any, error) { return t.secret, nil },
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired())
	if err != nil {
		return 0, "", fmt.Errorf("parse token: %w", err)
	}
	id, err := strconv.ParseInt(c.Subject, 10, 64)
	if err != nil || id <= 0 {
		return 0, "", fmt.Errorf("parse token: bad subject %q", c.Subject)
	}
	ok, err := t.userExists(context.Background(), id)
	if err != nil {
		return 0, "", fmt.Errorf("parse token: %w: %w", errUserLookup, err)
	}
	if !ok {
		return 0, "", fmt.Errorf("parse token: user %d: %w", id, ErrUnknownUser)
	}
	return id, c.Username, nil
}

// Middleware rejects requests without a valid "Authorization: Bearer <jwt>"
// with 401 and stores the verified user ID for UserID.
func (t *Tokens) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		raw, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		if !ok || raw == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "missing bearer token"})
			return
		}
		id, name, err := t.ParseUser(raw)
		if errors.Is(err, errUserLookup) {
			c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "internal error"})
			return
		}
		if errors.Is(err, ErrUnknownUser) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "session expired, sign in again"})
			return
		}
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid or expired token"})
			return
		}
		c.Set(userIDKey, id)
		c.Set(usernameKey, name)
		c.Next()
	}
}

// UserID returns the ID set by Middleware. Handlers must never take a user
// ID from the request body, path or query.
func UserID(c *gin.Context) int64 {
	return c.GetInt64(userIDKey)
}

// Username returns the username claim of the token verified by Middleware.
func Username(c *gin.Context) string {
	return c.GetString(usernameKey)
}

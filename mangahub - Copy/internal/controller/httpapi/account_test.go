package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"mangahub/internal/controller/auth"
	"mangahub/internal/model/store"
)

// noCatalog is never dialed by account routes.
const noCatalog = "127.0.0.1:1"

func do(t *testing.T, method, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("%s %s: response is not JSON: %v", method, url, err)
	}
	return resp.StatusCode, out
}

func creds(user, pass string) string {
	b, err := json.Marshal(map[string]string{"username": user, "password": pass})
	if err != nil {
		panic(err) // a map of strings always marshals
	}
	return string(b)
}

func register(t *testing.T, base, user, pass string) {
	t.Helper()
	if code, body := do(t, "POST", base+"/api/auth/register", "", creds(user, pass)); code != http.StatusCreated {
		t.Fatalf("register %s: got %d %v, want 201", user, code, body)
	}
}

func login(t *testing.T, base, user, pass string) string {
	t.Helper()
	code, body := do(t, "POST", base+"/api/auth/login", "", creds(user, pass))
	tok, _ := body["token"].(string)
	if code != http.StatusOK || tok == "" {
		t.Fatalf("login %s: got %d %v, want 200 with token", user, code, body)
	}
	return tok
}

func TestRegisterLoginAndProtectedRoute(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := newTestBackendWithStore(t, noCatalog, st)

	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")

	code, body := do(t, "GET", srv.URL+"/api/library", tok, "")
	if items, ok := body["items"].([]any); code != http.StatusOK || !ok || len(items) != 0 {
		t.Fatalf("GET /api/library: got %d %v, want 200 with empty items array", code, body)
	}

	u, err := st.UserByUsername(context.Background(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(u.PasswordHash, "$2") || strings.Contains(u.PasswordHash, "secret123") {
		t.Fatalf("password_hash %q is not a bcrypt hash", u.PasswordHash)
	}
}

func TestAccountErrors(t *testing.T) {
	srv := newTestBackend(t, noCatalog)
	register(t, srv.URL, "alice", "secret123")

	cases := []struct {
		name, path, body string
		want             int
	}{
		{"duplicate username", "/api/auth/register", creds("alice", "other-pass"), http.StatusConflict},
		{"wrong password", "/api/auth/login", creds("alice", "wrong-pass"), http.StatusUnauthorized},
		{"unknown user", "/api/auth/login", creds("nobody", "secret123"), http.StatusUnauthorized},
		{"empty username", "/api/auth/register", creds("", "secret123"), http.StatusBadRequest},
		{"short username", "/api/auth/register", creds("ab", "secret123"), http.StatusBadRequest},
		{"bad username chars", "/api/auth/register", creds("bob smith", "secret123"), http.StatusBadRequest},
		{"short password", "/api/auth/register", creds("bob", "123"), http.StatusBadRequest},
		{"password over 72 bytes", "/api/auth/register", creds("bob", strings.Repeat("x", 73)), http.StatusBadRequest},
		{"malformed JSON", "/api/auth/register", `{"username":`, http.StatusBadRequest},
		{"login empty body", "/api/auth/login", ``, http.StatusBadRequest},
	}
	for _, c := range cases {
		code, body := do(t, "POST", srv.URL+c.path, "", c.body)
		if code != c.want || body["error"] == nil {
			t.Errorf("%s: got %d %v, want %d with error field", c.name, code, body, c.want)
		}
	}
}

func TestProtectedRouteRejectsBadTokens(t *testing.T) {
	srv := newTestBackend(t, noCatalog)
	register(t, srv.URL, "alice", "secret123")
	valid := login(t, srv.URL, "alice", "secret123")

	otherKey, err := auth.NewTokens("another-secret-0123456789", time.Hour, anyUser).Issue(1, "alice")
	if err != nil {
		t.Fatal(err)
	}
	expired, err := auth.NewTokens(testSecret, -time.Minute, anyUser).Issue(1, "alice")
	if err != nil {
		t.Fatal(err)
	}
	unsigned, err := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"sub": "1", "exp": time.Now().Add(time.Hour).Unix(),
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}

	// Change the first signature character: the last base64url character of a
	// 32-byte HMAC carries padding bits, so editing the tail can decode to the
	// same signature (this made the test flaky).
	sig := strings.LastIndexByte(valid, '.') + 1
	flipped := byte('A')
	if valid[sig] == 'A' {
		flipped = 'B'
	}
	tampered := valid[:sig] + string(flipped) + valid[sig+1:]

	cases := map[string]string{ // name -> raw Authorization header
		"no header":       "",
		"no Bearer":       valid,
		"garbage token":   "Bearer not-a-jwt",
		"wrong secret":    "Bearer " + otherKey,
		"expired":         "Bearer " + expired,
		"alg none":        "Bearer " + unsigned,
		"tampered":        "Bearer " + tampered,
		"empty Bearer":    "Bearer ",
		"lowercase basic": "basic " + valid,
	}
	for name, header := range cases {
		req, err := http.NewRequest("GET", srv.URL+"/api/library", nil)
		if err != nil {
			t.Fatal(err)
		}
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, resp.StatusCode)
		}
	}
}

// The user ID comes only from the verified JWT: A sees only A's rows, and
// query/body attempts to name another user are ignored.
func TestLibraryIsolatedPerUser(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := newTestBackendWithStore(t, noCatalog, st)
	register(t, srv.URL, "alice", "secret123")
	register(t, srv.URL, "bob", "secret456")
	ctx := context.Background()
	alice, err := st.UserByUsername(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.UserByUsername(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToLibrary(ctx, alice.ID, "naruto", "reading"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddToLibrary(ctx, bob.ID, "one-piece", "completed"); err != nil {
		t.Fatal(err)
	}

	tok := login(t, srv.URL, "alice", "secret123")
	for _, url := range []string{"/api/library", "/api/library?user_id=2", "/api/library?username=bob"} {
		code, body := do(t, "GET", srv.URL+url, tok, `{"user_id":2}`)
		items, _ := body["items"].([]any)
		if code != http.StatusOK || len(items) != 1 || items[0].(map[string]any)["manga_id"] != "naruto" {
			t.Errorf("alice GET %s: got %d %v, want only naruto", url, code, body)
		}
	}
}

func TestLoginWorksAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "backend.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestBackendWithStore(t, noCatalog, st)
	register(t, srv.URL, "alice", "secret123")
	srv.Close()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv = newTestBackendWithStore(t, noCatalog, st)
	login(t, srv.URL, "alice", "secret123")
	if code, _ := do(t, "POST", srv.URL+"/api/auth/register", "", creds("alice", "secret123")); code != http.StatusConflict {
		t.Fatalf("re-register after restart: got %d, want 409", code)
	}
}

// Concurrent registrations of one name: exactly one wins, the rest get 409.
func TestConcurrentRegisterSameUsername(t *testing.T) {
	srv := newTestBackend(t, noCatalog)
	const n = 8
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Post(srv.URL+"/api/auth/register", "application/json",
				bytes.NewBufferString(creds("racer", "secret123")))
			if err != nil {
				t.Error(err)
				return
			}
			resp.Body.Close()
			codes <- resp.StatusCode
		}()
	}
	wg.Wait()
	close(codes)
	count := map[int]int{}
	for c := range codes {
		count[c]++
	}
	if count[http.StatusCreated] != 1 || count[http.StatusConflict] != n-1 {
		t.Fatalf("got status counts %v, want one 201 and %d x 409", count, n-1)
	}
}

// A body over maxBodyBytes is cut off at the limit and rejected with 400.
func TestOversizedBodyRejected(t *testing.T) {
	srv := newTestBackend(t, noCatalog)
	big := `{"username":"alice","password":"` + strings.Repeat("x", 2*maxBodyBytes) + `"}`
	code, body := do(t, "POST", srv.URL+"/api/auth/register", "", big)
	if code != http.StatusBadRequest || body["error"] == nil {
		t.Fatalf("got %d %v, want 400 with error", code, body)
	}
}

// anyUser is the user lookup for tests that do not exercise the deleted-user check.
func anyUser(context.Context, int64) (bool, error) { return true, nil }

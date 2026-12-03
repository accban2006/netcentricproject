package httpapi

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mangahub/internal/controller/auth"
	"mangahub/internal/model/protocol"
	"mangahub/internal/model/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// putProgress sends PUT /api/library/:id/progress as the TUI does.
func putProgress(t *testing.T, base, token, session, mangaID, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, base+"/api/library/"+mangaID+"/progress", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if session != "" {
		req.Header.Set("X-Session-ID", session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("PUT progress: response is not JSON: %v", err)
	}
	return resp.StatusCode, out
}

func libraryItems(t *testing.T, base, token string) []map[string]any {
	t.Helper()
	code, body := do(t, "GET", base+"/api/library", token, "")
	if code != http.StatusOK {
		t.Fatalf("GET /api/library: %d %v", code, body)
	}
	var items []map[string]any
	for _, it := range body["items"].([]any) {
		items = append(items, it.(map[string]any))
	}
	return items
}

type tcpSession struct {
	conn net.Conn
	r    *bufio.Reader
	id   string
}

func dialSession(t *testing.T, addr, token string) *tcpSession {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.Write([]byte(`{"type":"auth","token":"` + token + `"}` + "\n")); err != nil {
		t.Fatal(err)
	}
	s := &tcpSession{conn: conn, r: bufio.NewReader(conn)}
	var ack protocol.TCPAuthResult
	if line := s.next(t, 2*time.Second); line == nil || json.Unmarshal(line, &ack) != nil || ack.Type != "auth_ok" {
		t.Fatalf("TCP auth: got %q", line)
	}
	s.id = ack.SessionID
	return s
}

// next returns the next line, or nil if none arrives within d.
func (s *tcpSession) next(t *testing.T, d time.Duration) []byte {
	t.Helper()
	s.conn.SetReadDeadline(time.Now().Add(d))
	line, err := s.r.ReadBytes('\n')
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return nil
	}
	if err != nil {
		t.Fatalf("TCP read: %v", err)
	}
	return line
}

func TestLibraryAddAndList(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")

	code, e := do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"naruto"}`)
	if code != http.StatusCreated || e["title"] != "Naruto" || e["status"] != "plan_to_read" ||
		e["current_chapter"] != 0.0 || e["total_chapters"] != 700.0 || e["version"] != 1.0 {
		t.Fatalf("add naruto: %d %v", code, e)
	}
	if code, e := do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"bleach","status":"reading"}`); code != http.StatusCreated || e["status"] != "reading" {
		t.Fatalf("add bleach as reading: %d %v", code, e)
	}

	errCases := []struct {
		name, body string
		want       int
	}{
		{"duplicate", `{"manga_id":"naruto","status":"reading"}`, http.StatusConflict},
		{"unknown status", `{"manga_id":"one-piece","status":"dropped"}`, http.StatusBadRequest},
		{"missing manga_id", `{"status":"reading"}`, http.StatusBadRequest},
		{"not JSON", `manga=one-piece`, http.StatusBadRequest},
		{"unknown manga", `{"manga_id":"no-such-manga"}`, http.StatusNotFound},
	}
	for _, tc := range errCases {
		if code, body := do(t, "POST", srv.URL+"/api/library", tok, tc.body); code != tc.want || body["error"] == nil {
			t.Errorf("%s: got %d %v, want %d with error", tc.name, code, body, tc.want)
		}
	}
	if code, _ := do(t, "POST", srv.URL+"/api/library", "", `{"manga_id":"one-piece"}`); code != http.StatusUnauthorized {
		t.Errorf("add without token: %d, want 401", code)
	}

	items := libraryItems(t, srv.URL, tok)
	if len(items) != 2 {
		t.Fatalf("library has %d items, want 2: %v", len(items), items)
	}
	for _, it := range items {
		if it["title"] == "" || it["total_chapters"] == 0.0 {
			t.Errorf("library item lacks catalog info: %v", it)
		}
	}
}

// IO-J02: a correctly signed token whose user no longer exists (backend.db
// wiped, JWT_SECRET kept) is a stale session: every authenticated route
// answers 401, not an empty library or a 500 from the FK.
func TestLibraryAddWithTokenOfMissingUser(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)
	ghost, err := auth.NewTokens(testSecret, time.Hour, anyUser).Issue(999, "ghost")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ method, path, body string }{
		{"GET", "/api/library", ""},
		{"POST", "/api/library", `{"manga_id":"naruto"}`},
		{"PUT", "/api/library/naruto/progress", `{"current_chapter":1}`},
		{"GET", "/ws", ""},
	} {
		code, body := do(t, r.method, srv.URL+r.path, ghost, r.body)
		if code != http.StatusUnauthorized || body["error"] != "session expired, sign in again" {
			t.Errorf("%s %s: got %d %v, want 401 session expired", r.method, r.path, code, body)
		}
	}
}

// X04: invalid progress is rejected with 400 and the stored row is unchanged.
func TestProgressValidation(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"naruto"}`) // 700 chapters

	if code, e := putProgress(t, srv.URL, tok, "", "naruto", `{"current_chapter":700,"status":"completed"}`); code != http.StatusOK ||
		e["current_chapter"] != 700.0 || e["status"] != "completed" || e["version"] != 2.0 {
		t.Fatalf("chapter = total: %d %v, want 200 version 2", code, e)
	}
	if code, e := putProgress(t, srv.URL, tok, "", "naruto", `{"current_chapter":0}`); code != http.StatusOK ||
		e["current_chapter"] != 0.0 || e["status"] != "completed" || e["version"] != 3.0 {
		t.Fatalf("chapter 0 without status: %d %v, want 200, status kept, version 3", code, e)
	}

	cases := []struct {
		name, manga, body string
		want              int
	}{
		{"above total", "naruto", `{"current_chapter":701}`, http.StatusBadRequest},
		{"negative", "naruto", `{"current_chapter":-1}`, http.StatusBadRequest},
		{"fraction", "naruto", `{"current_chapter":2.5}`, http.StatusBadRequest},
		{"string", "naruto", `{"current_chapter":"5"}`, http.StatusBadRequest},
		{"missing chapter", "naruto", `{"status":"reading"}`, http.StatusBadRequest},
		{"bad status", "naruto", `{"current_chapter":5,"status":"dropped"}`, http.StatusBadRequest},
		{"not in library", "bleach", `{"current_chapter":5}`, http.StatusNotFound},
		{"unknown manga", "no-such-manga", `{"current_chapter":5}`, http.StatusNotFound},
	}
	for _, tc := range cases {
		if code, body := putProgress(t, srv.URL, tok, "", tc.manga, tc.body); code != tc.want || body["error"] == nil {
			t.Errorf("%s: got %d %v, want %d with error", tc.name, code, body, tc.want)
		}
	}
	if code, body := putProgress(t, srv.URL, tok, "", "naruto", `{"current_chapter":701}`); !strings.Contains(body["error"].(string), "between 0 and 700") {
		t.Errorf("above-total message: %d %v", code, body)
	}
	if code, _ := putProgress(t, srv.URL, "", "", "naruto", `{"current_chapter":5}`); code != http.StatusUnauthorized {
		t.Errorf("no token: %d, want 401", code)
	}

	items := libraryItems(t, srv.URL, tok)
	if len(items) != 1 || items[0]["current_chapter"] != 0.0 || items[0]["version"] != 3.0 {
		t.Fatalf("after rejected updates the row changed: %v", items)
	}
}

// D02 / PDF p.5: version is server-side and the user comes from the JWT, so
// "version" and "user_id" in the PUT body must have no effect.
func TestProgressIgnoresClientVersionAndUserID(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)
	register(t, srv.URL, "alice", "secret123")
	register(t, srv.URL, "bob", "secret123") // user ID 2
	alice := login(t, srv.URL, "alice", "secret123")
	bob := login(t, srv.URL, "bob", "secret123")
	do(t, "POST", srv.URL+"/api/library", alice, `{"manga_id":"naruto"}`)
	do(t, "POST", srv.URL+"/api/library", bob, `{"manga_id":"naruto"}`)

	code, e := putProgress(t, srv.URL, alice, "", "naruto", `{"current_chapter":5,"version":999,"user_id":2}`)
	if code != http.StatusOK || e["version"] != 2.0 || e["current_chapter"] != 5.0 {
		t.Fatalf("PUT with client version/user_id: %d %v, want 200 version 2 chapter 5", code, e)
	}
	if items := libraryItems(t, srv.URL, bob); len(items) != 1 || items[0]["version"] != 1.0 || items[0]["current_chapter"] != 0.0 {
		t.Fatalf("bob's row changed by alice's request: %v", items)
	}
}

// X05 / F03-4..7: alice has sessions A1 and A2, carol has C. A1 updates over
// HTTP: A2 gets the event with the committed version, A1 gets nothing back,
// C gets nothing. Bob cannot change alice's row.
func TestProgressEventGoesToOtherSessionsOfSameUser(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, addr, newStore(t))
	register(t, srv.URL, "alice", "secret123")
	register(t, srv.URL, "carol", "secret123")
	register(t, srv.URL, "bob", "secret123")
	alice := login(t, srv.URL, "alice", "secret123")
	carol := login(t, srv.URL, "carol", "secret123")
	bob := login(t, srv.URL, "bob", "secret123")
	do(t, "POST", srv.URL+"/api/library", alice, `{"manga_id":"one-piece","status":"reading"}`)
	do(t, "POST", srv.URL+"/api/library", carol, `{"manga_id":"one-piece","status":"reading"}`)

	a1 := dialSession(t, tcpAddr, alice)
	a2 := dialSession(t, tcpAddr, alice)
	c := dialSession(t, tcpAddr, carol)

	if code, e := putProgress(t, srv.URL, alice, a1.id, "one-piece", `{"current_chapter":25}`); code != http.StatusOK || e["version"] != 2.0 {
		t.Fatalf("alice update: %d %v", code, e)
	}
	line := a2.next(t, 2*time.Second)
	var ev protocol.ProgressUpdated
	if line == nil || json.Unmarshal(line, &ev) != nil {
		t.Fatalf("A2 got %q, want a progress_updated line", line)
	}
	want := protocol.ProgressUpdated{Type: "progress_updated", MangaID: "one-piece", Chapter: 25, Status: "reading", Version: 2, UpdatedAt: ev.UpdatedAt}
	if ev != want || ev.UpdatedAt == "" {
		t.Fatalf("A2 got %+v, want %+v", ev, want)
	}
	if line := a1.next(t, 300*time.Millisecond); line != nil {
		t.Errorf("A1 (the sender) got its own event back: %q", line)
	}
	if line := c.next(t, 300*time.Millisecond); line != nil {
		t.Errorf("carol received alice's private event: %q", line)
	}

	// A rejected update publishes nothing.
	putProgress(t, srv.URL, alice, a1.id, "one-piece", `{"current_chapter":5000}`)
	if line := a2.next(t, 300*time.Millisecond); line != nil {
		t.Errorf("A2 got an event for a rejected update: %q", line)
	}

	// Bob has no one-piece row; his PUT cannot reach alice's row.
	if code, _ := putProgress(t, srv.URL, bob, "", "one-piece", `{"current_chapter":99}`); code != http.StatusNotFound {
		t.Errorf("bob updating one-piece: %d, want 404", code)
	}
	if items := libraryItems(t, srv.URL, alice); items[0]["current_chapter"] != 25.0 {
		t.Errorf("alice's row after bob's PUT: %v", items[0])
	}
	if line := a2.next(t, 300*time.Millisecond); line != nil {
		t.Errorf("alice got an event from bob's PUT: %q", line)
	}
}

func TestProgressCatalogDown(t *testing.T) {
	addr, stop := startSeededCatalog(t)
	srv := newTestBackend(t, addr)
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"naruto"}`)
	stop()

	start := time.Now()
	code, body := putProgress(t, srv.URL, tok, "", "naruto", `{"current_chapter":5}`)
	if code != http.StatusServiceUnavailable || body["error"] != "Catalog service unavailable" {
		t.Fatalf("PUT with catalog down: %d %v, want 503", code, body)
	}
	if code, _ := do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"bleach"}`); code != http.StatusServiceUnavailable {
		t.Fatalf("POST with catalog down: %d, want 503", code)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("catalog-down replies took %v, want bounded by the catalog timeout", d)
	}
	// The library itself is backend data and is still served, without titles.
	items := libraryItems(t, srv.URL, tok)
	if len(items) != 1 || items[0]["manga_id"] != "naruto" || items[0]["current_chapter"] != 0.0 {
		t.Fatalf("library with catalog down: %v", items)
	}
}

// X13: library rows and their versions survive a backend restart.
func TestLibrarySurvivesRestart(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	path := filepath.Join(t.TempDir(), "backend.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	srv := newTestBackendWithStore(t, addr, st)
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"naruto"}`)
	putProgress(t, srv.URL, tok, "", "naruto", `{"current_chapter":42,"status":"reading"}`)
	srv.Close()
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv = newTestBackendWithStore(t, addr, st)
	tok = login(t, srv.URL, "alice", "secret123")
	items := libraryItems(t, srv.URL, tok)
	if len(items) != 1 || items[0]["current_chapter"] != 42.0 || items[0]["status"] != "reading" || items[0]["version"] != 2.0 {
		t.Fatalf("library after restart: %v", items)
	}
}

package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"mangahub/internal/model/protocol"
)

// F03-4 / X14: concurrent PUTs on the same row. Every committed update gets a
// distinct version, none is lost, the final row is the one with the highest
// version, and the other session receives one event per committed update.
func TestReviewConcurrentProgressUpdatesSameRow(t *testing.T) {
	const n = 20
	addr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, addr, newStore(t))
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"naruto"}`)
	sender := dialSession(t, tcpAddr, tok)
	other := dialSession(t, tcpAddr, tok)

	var mu sync.Mutex
	chapterOf := map[float64]float64{} // version -> chapter in the PUT reply
	var wg sync.WaitGroup
	for i := 1; i <= n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, e := putProgress(t, srv.URL, tok, sender.id, "naruto", fmt.Sprintf(`{"current_chapter":%d}`, i))
			if code != http.StatusOK {
				t.Errorf("PUT %d: %d %v", i, code, e)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if _, dup := chapterOf[e["version"].(float64)]; dup {
				t.Errorf("version %v returned twice", e["version"])
			}
			chapterOf[e["version"].(float64)] = e["current_chapter"].(float64)
		}()
	}
	wg.Wait()
	for v := 2; v <= n+1; v++ {
		if _, ok := chapterOf[float64(v)]; !ok {
			t.Fatalf("no PUT reply carried version %d (got %v)", v, chapterOf)
		}
	}
	items := libraryItems(t, srv.URL, tok)
	if items[0]["version"] != float64(n+1) || items[0]["current_chapter"] != chapterOf[float64(n+1)] {
		t.Fatalf("final row %v, want version %d chapter %v", items[0], n+1, chapterOf[float64(n+1)])
	}

	seen := map[int]int{}
	for range n {
		line := other.next(t, 2*time.Second)
		var ev protocol.ProgressUpdated
		if line == nil || json.Unmarshal(line, &ev) != nil {
			t.Fatalf("other session: got %q after %d events, want %d events", line, len(seen), n)
		}
		seen[ev.Version] = ev.Chapter
	}
	for v, ch := range seen {
		if float64(ch) != chapterOf[float64(v)] {
			t.Errorf("event version %d has chapter %d, committed reply had %v", v, ch, chapterOf[float64(v)])
		}
	}
	if len(seen) != n {
		t.Fatalf("other session got %d distinct versions, want %d", len(seen), n)
	}
	if line := sender.next(t, 300*time.Millisecond); line != nil {
		t.Errorf("sender session got its own event back: %q", line)
	}
}

// F03-6/7: X-Session-ID only excludes; naming another user's session neither
// sends that user the event nor hides it from the caller's own sessions.
func TestReviewSessionHeaderOfAnotherUser(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, addr, newStore(t))
	register(t, srv.URL, "alice", "secret123")
	register(t, srv.URL, "carol", "secret123")
	alice := login(t, srv.URL, "alice", "secret123")
	carol := login(t, srv.URL, "carol", "secret123")
	do(t, "POST", srv.URL+"/api/library", alice, `{"manga_id":"bleach"}`)
	a1 := dialSession(t, tcpAddr, alice)
	a2 := dialSession(t, tcpAddr, alice)
	c := dialSession(t, tcpAddr, carol)

	for i, hdr := range []string{c.id, "made-up-session"} {
		if code, e := putProgress(t, srv.URL, alice, hdr, "bleach", fmt.Sprintf(`{"current_chapter":%d}`, i+1)); code != http.StatusOK {
			t.Fatalf("PUT with X-Session-ID %q: %d %v", hdr, code, e)
		}
		for name, s := range map[string]*tcpSession{"A1": a1, "A2": a2} {
			if line := s.next(t, 2*time.Second); line == nil {
				t.Errorf("X-Session-ID %q: alice's %s got nothing", hdr, name)
			}
		}
		if line := c.next(t, 300*time.Millisecond); line != nil {
			t.Errorf("X-Session-ID %q: carol got alice's event %q", hdr, line)
		}
	}
}

// F03-1: concurrent POSTs of the same manga create exactly one row.
func TestReviewConcurrentAddSameManga(t *testing.T) {
	const n = 10
	addr, _ := startSeededCatalog(t)
	srv := newTestBackend(t, addr)
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _ := do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"one-piece"}`)
			codes <- code
		}()
	}
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for c := range codes {
		got[c]++
	}
	if got[http.StatusCreated] != 1 || got[http.StatusConflict] != n-1 {
		t.Fatalf("status counts %v, want one 201 and %d 409", got, n-1)
	}
	if items := libraryItems(t, srv.URL, tok); len(items) != 1 {
		t.Fatalf("library has %d rows, want 1", len(items))
	}
}

// F03-3 and path/body edges: every bad input is a JSON 4xx, the row is not
// changed and no event is published.
func TestReviewProgressInputEdges(t *testing.T) {
	addr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, addr, newStore(t))
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"death-note"}`) // 108 chapters
	watcher := dialSession(t, tcpAddr, tok)

	cases := []struct {
		name, manga, body string
		want              int
	}{
		{"null chapter", "death-note", `{"current_chapter":null}`, http.StatusBadRequest},
		{"exponent", "death-note", `{"current_chapter":1e2}`, http.StatusBadRequest},
		{"overflow", "death-note", `{"current_chapter":99999999999999999999}`, http.StatusBadRequest},
		{"empty body", "death-note", ``, http.StatusBadRequest},
		{"array body", "death-note", `[5]`, http.StatusBadRequest},
		{"one above total", "death-note", `{"current_chapter":109}`, http.StatusBadRequest},
		{"status wrong case", "death-note", `{"current_chapter":5,"status":"Reading"}`, http.StatusBadRequest},
		{"id wrong case", "Death-Note", `{"current_chapter":5}`, http.StatusNotFound},
		{"invalid utf-8 id", "%FF", `{"current_chapter":5}`, http.StatusBadRequest},
		{"encoded slash id", "death-note%2Fx", `{"current_chapter":5}`, http.StatusNotFound},
	}
	for _, tc := range cases {
		if code, body := putProgress(t, srv.URL, tok, "", tc.manga, tc.body); code != tc.want || body["error"] == nil {
			t.Errorf("%s: got %d %v, want %d with error", tc.name, code, body, tc.want)
		}
	}
	if line := watcher.next(t, 300*time.Millisecond); line != nil {
		t.Errorf("rejected updates published %q", line)
	}
	if items := libraryItems(t, srv.URL, tok); items[0]["current_chapter"] != 0.0 || items[0]["version"] != 1.0 {
		t.Fatalf("row changed by rejected updates: %v", items[0])
	}
	// The boundary itself is accepted.
	if code, e := putProgress(t, srv.URL, tok, "", "death-note", `{"current_chapter":108}`); code != http.StatusOK || e["version"] != 2.0 {
		t.Fatalf("chapter = total 108: %d %v", code, e)
	}
}

// F06 x F03: with the catalog down a PUT is 503, the row is unchanged and no
// TCP event goes out.
func TestReviewProgressCatalogDownPublishesNothing(t *testing.T) {
	addr, stop := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, addr, newStore(t))
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	do(t, "POST", srv.URL+"/api/library", tok, `{"manga_id":"naruto"}`)
	watcher := dialSession(t, tcpAddr, tok)
	stop()

	if code, body := putProgress(t, srv.URL, tok, "", "naruto", `{"current_chapter":5}`); code != http.StatusServiceUnavailable {
		t.Fatalf("PUT with catalog down: %d %v", code, body)
	}
	if line := watcher.next(t, 300*time.Millisecond); line != nil {
		t.Errorf("event published although the update was not committed: %q", line)
	}
	if items := libraryItems(t, srv.URL, tok); items[0]["current_chapter"] != 0.0 || items[0]["version"] != 1.0 {
		t.Fatalf("row changed: %v", items[0])
	}
}

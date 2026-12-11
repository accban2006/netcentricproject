package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

const slowReply = 800 * time.Millisecond

// newSlowBackend fakes the backend's manga endpoints so the test controls
// which reply arrives first.
func newSlowBackend(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","catalog":"up"}`))
	})
	mux.HandleFunc("/api/manga", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("q") {
		case "slow":
			time.Sleep(slowReply)
			w.Write([]byte(`{"items":[{"id":"slow","title":"Slow Result","genres":[]}]}`))
		case "fast":
			w.Write([]byte(`{"items":[{"id":"fast","title":"Fast Result","genres":[]}]}`))
		case "down":
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"error":"Catalog service unavailable"}`))
		default:
			w.Write([]byte(`{"items":[{"id":"a","title":"Alpha","genres":[]},{"id":"b","title":"Beta","genres":[]}]}`))
		}
	})
	mux.HandleFunc("/api/manga/a", func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(slowReply)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"id":"a","title":"Alpha","genres":[]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func runSimApp(t *testing.T, backendURL string) *App {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	screen.SetSize(120, 40)
	a := New(backendURL, noTCP, noUDP)
	a.app.SetScreen(screen)
	done := make(chan error, 1)
	go func() { done <- a.Run() }()
	t.Cleanup(func() {
		a.app.Stop()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	a.app.QueueUpdateDraw(func() { a.pages.SwitchToPage("browse") })
	return a
}

func waitBrowse(t *testing.T, a *App, what string, ok func(browseState) bool) browseState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s := readBrowse(a)
		if ok(s) {
			return s
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; state=%+v", what, s)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A slow search followed by a fast one: the UI stays responsive meanwhile and
// the late reply of the first search never replaces the newer result.
func TestReviewSupersededSearchIsDropped(t *testing.T) {
	a := runSimApp(t, newSlowBackend(t).URL)
	a.app.QueueUpdateDraw(func() { a.search("slow") })

	start := time.Now()
	s := readBrowse(a) // must not wait for the slow HTTP reply
	if elapsed := time.Since(start); elapsed > slowReply/2 || !strings.Contains(s.msg, "Searching") {
		t.Fatalf("UI read took %v with msg %q; want an immediate 'Searching...'", elapsed, s.msg)
	}

	a.app.QueueUpdateDraw(func() { a.search("fast") })
	waitBrowse(t, a, "fast result", func(s browseState) bool {
		return len(s.items) == 1 && s.items[0] == "Fast Result"
	})
	time.Sleep(slowReply + 300*time.Millisecond) // let the slow reply arrive
	s = readBrowse(a)
	if len(s.items) != 1 || s.items[0] != "Fast Result" || !strings.Contains(s.msg, "1 result(s)") {
		t.Fatalf("after the stale reply: items %v msg %q; want [Fast Result] and its result count", s.items, s.msg)
	}
}

// A details reload still in flight when a newer search fails must not wipe
// the newer "Catalog service unavailable" message.
func TestReviewStaleDetailsReplyKeepsNewerMessage(t *testing.T) {
	a := runSimApp(t, newSlowBackend(t).URL)
	a.app.QueueUpdateDraw(func() { a.search("") })
	waitBrowse(t, a, "two results", func(s browseState) bool { return len(s.items) == 2 })

	a.app.QueueUpdateDraw(func() { a.loadDetails("a") }) // slow GET /api/manga/a
	a.app.QueueUpdateDraw(func() { a.search("down") })
	const want = "Search failed: Catalog service unavailable"
	waitBrowse(t, a, "catalog error", func(s browseState) bool { return s.msg == want })

	time.Sleep(slowReply + 300*time.Millisecond) // let the details reply arrive
	if s := readBrowse(a); s.msg != want {
		t.Fatalf("after the stale details reply msg = %q, want %q", s.msg, want)
	}
}

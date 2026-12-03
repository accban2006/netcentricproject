package client

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/httpapi"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/protocol"
	"mangahub/internal/model/store"
)

// newLibraryBackend fakes GET /api/library: the first call answers at once,
// later calls answer after slowReply with the same v1 row, i.e. a reply that
// read the database before a newer update was committed.
func newLibraryBackend(t *testing.T) *httptest.Server {
	t.Helper()
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","catalog":"up"}`))
	})
	mux.HandleFunc("/api/library", func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) > 1 {
			time.Sleep(slowReply)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[{"manga_id":"x","title":"X","total_chapters":50,"status":"reading","current_chapter":0,"version":1}]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func startLibrarySim(t *testing.T) simApp {
	t.Helper()
	s := startSim(t, newLibraryBackend(t).URL, noTCP)
	s.app.QueueUpdateDraw(func() {
		s.token = "test-token"
		s.pages.SwitchToPage("library")
		s.loadLibrary()
	})
	s.waitFor(t, "first library load", func(st libraryState) bool {
		return len(st.rows) == 1 && strings.HasSuffix(st.rows[0], "v1")
	})
	return s
}

// Events can arrive out of order (two PUTs publish concurrently): an older
// version must never overwrite a newer one.
func TestReviewOutOfOrderEventsKeepNewestVersion(t *testing.T) {
	s := startLibrarySim(t)
	s.app.QueueUpdateDraw(func() {
		s.applyProgress(protocol.ProgressUpdated{MangaID: "x", Chapter: 30, Status: "reading", Version: 3})
		s.applyProgress(protocol.ProgressUpdated{MangaID: "x", Chapter: 20, Status: "reading", Version: 2})
	})
	st := s.waitFor(t, "v3 shown", func(st libraryState) bool { return strings.HasSuffix(st.rows[0], "v3") })
	if st.rows[0] != "X | reading  ch 30/50  v3" {
		t.Fatalf("row %q, want chapter 30 v3", st.rows[0])
	}
}

// A library reload that started before an update was committed and returns
// after its TCP event was applied must not roll the row back to the old version.
func TestReviewStaleLibraryReplyDoesNotUndoSyncedEvent(t *testing.T) {
	s := startLibrarySim(t)
	s.app.QueueUpdateDraw(func() {
		s.loadLibrary() // slow: answers v1 after slowReply
		s.applyProgress(protocol.ProgressUpdated{MangaID: "x", Chapter: 5, Status: "reading", Version: 2})
	})
	s.waitFor(t, "event applied", func(st libraryState) bool { return strings.HasSuffix(st.rows[0], "v2") })
	time.Sleep(slowReply + 400*time.Millisecond)
	if st := s.state(); st.rows[0] != "X | reading  ch 5/50  v2" {
		t.Fatalf("after the stale reload the row is %q, want the synced \"ch 5/50  v2\"", st.rows[0])
	}
}

// While TCP is down no events arrive. After the TUI reconnects, the row must
// show the update made meanwhile, without the user pressing F3.
func TestReviewResyncAfterTCPReconnect(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cc, err := catalogclient.New(catalogAddr, 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	tokens := auth.NewTokens("tui-review-secret-0123456789", time.Hour, anyUser)
	hub := tcphub.New(tokens, time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpAddr := ln.Addr().String()
	go hub.Serve(ln)
	srv := httptest.NewServer(httpapi.NewRouter(cc, st, tokens, hub, nil, wshub.New(nil), ""))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := &http.Client{Timeout: httpTimeout}
	tok, err := authenticate(ctx, client, srv.URL, "frank", "secret123", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addToLibrary(ctx, client, srv.URL, tok, "death-note"); err != nil {
		t.Fatal(err)
	}

	b := startSim(t, srv.URL, tcpAddr)
	b.signIn(t, "frank", "secret123", false)
	b.waitFor(t, "B row v1", func(s libraryState) bool { return len(s.rows) == 1 && strings.HasSuffix(s.rows[0], "v1") })

	ln.Close() // Serve closes every session
	b.waitFor(t, "B disconnected", func(s libraryState) bool { return strings.HasPrefix(s.tcp, "disconnected") })
	if _, err := updateProgress(ctx, client, srv.URL, tok, "", "death-note", 40, "reading"); err != nil {
		t.Fatal(err)
	}
	ln2, err := net.Listen("tcp", tcpAddr)
	if err != nil {
		t.Skipf("cannot re-listen on %s: %v", tcpAddr, err)
	}
	go hub.Serve(ln2)
	t.Cleanup(func() { ln2.Close() })
	b.waitFor(t, "B reconnected", func(s libraryState) bool { return s.tcp == "connected" })

	time.Sleep(time.Second)
	if s := b.state(); s.rows[0] != "Death Note | reading  ch 40/108  v2" {
		t.Fatalf("after reconnect B still shows %q, want the update made while it was offline (ch 40 v2)", s.rows[0])
	}
}

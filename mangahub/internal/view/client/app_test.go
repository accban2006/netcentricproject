package client

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/httpapi"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/store"
)

// noTCP refuses connections, for tests that do not exercise progress sync.
const noTCP = "127.0.0.1:1"

// noUDP has no listener, for tests that do not exercise chapter alerts.
const noUDP = "127.0.0.1:1"

func TestFetchStatus(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/health" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","catalog":"unavailable"}`))
	}))
	defer up.Close()

	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()

	cases := map[string]struct{ url, want string }{
		"backend up, catalog down": {up.URL, "HTTP: connected  Catalog: unavailable"},
		"backend not running":      {downURL, "HTTP: disconnected  Catalog: unknown"},
	}
	for name, c := range cases {
		got := fetchStatus(context.Background(), &http.Client{}, c.url)
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want it to contain %q", name, got, c.want)
		}
	}
}

// newBackend runs the real Gin router with a temp SQLite file. The catalog
// address is never dialed by account routes.
func newBackend(t *testing.T) *httptest.Server {
	t.Helper()
	return newBackendWithCatalog(t, "127.0.0.1:1")
}

func newBackendWithCatalog(t *testing.T, catalogAddr string) *httptest.Server {
	t.Helper()
	srv, _ := startBackend(t, catalogAddr)
	return srv
}

// startBackend runs the real Gin router and the TCP progress hub on loopback
// ports, with a temp SQLite file.
func startBackend(t *testing.T, catalogAddr string) (srv *httptest.Server, tcpAddr string) {
	t.Helper()
	srv, tcpAddr, _ = startChatBackend(t, catalogAddr)
	return srv, tcpAddr
}

// startChatBackend is startBackend that also returns the WebSocket chat hub.
func startChatBackend(t *testing.T, catalogAddr string) (srv *httptest.Server, tcpAddr string, chat *wshub.Hub) {
	t.Helper()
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
	tokens := auth.NewTokens("tui-test-secret-0123456789", time.Hour, anyUser)
	hub := tcphub.New(tokens, time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go hub.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	chat = wshub.New(nil)
	srv = httptest.NewServer(httpapi.NewRouter(cc, st, tokens, hub, nil, chat, ""))
	t.Cleanup(srv.Close)
	t.Cleanup(chat.Close) // runs before srv.Close: upgraded connections are not tracked by httptest
	return srv, ln.Addr().String(), chat
}

func TestAuthenticate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := newBackend(t)
	ctx := context.Background()
	c := &http.Client{Timeout: 10 * time.Second} // bcrypt is ~1s per call under -race

	if tok, err := authenticate(ctx, c, srv.URL, "alice", "secret123", true); err != nil || tok == "" {
		t.Fatalf("register+login: token=%q err=%v", tok, err)
	}
	if tok, err := authenticate(ctx, c, srv.URL, "alice", "secret123", false); err != nil || tok == "" {
		t.Fatalf("login: token=%q err=%v", tok, err)
	}

	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close()
	// Accepts TCP but never answers, so only the client timeout ends the call.
	hung, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer hung.Close()
	hungURL := "http://" + hung.Addr().String()
	errCases := []struct {
		name, url, user, pass string
		register              bool
		want                  string
	}{
		{"duplicate", srv.URL, "alice", "secret123", true, "username already taken"},
		{"wrong password", srv.URL, "alice", "nope-nope", false, "invalid username or password"},
		{"invalid input", srv.URL, "a", "secret123", true, "username must be 3-32 characters"},
		{"backend down", downURL, "alice", "secret123", false, "server unreachable"},
	}
	for _, tc := range errCases {
		_, err := authenticate(ctx, c, tc.url, tc.user, tc.pass, tc.register)
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: got err %v, want %q", tc.name, err, tc.want)
		}
	}
	short := &http.Client{Timeout: 200 * time.Millisecond}
	if _, err := authenticate(ctx, short, hungURL, "alice", "secret123", false); err == nil || err.Error() != "server timed out" {
		t.Errorf("hung backend: got err %v, want %q", err, "server timed out")
	}
}

// TestLoginScreenFlow drives the real tview app on a simulated terminal:
// type credentials, press Register, and expect the header to show the user.
func TestLoginScreenFlow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := newBackend(t)
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	screen.SetSize(100, 30)

	a := New(srv.URL, noTCP, noUDP)
	a.app.SetScreen(screen)
	done := make(chan error, 1)
	go func() { done <- a.Run() }()
	defer func() {
		a.quit()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}()

	// uiState reads widgets on the UI goroutine, as the app itself must.
	uiState := func() (header, msg, page string) {
		ch := make(chan [3]string, 1)
		a.app.QueueUpdate(func() {
			p, _ := a.pages.GetFrontPage()
			ch <- [3]string{a.header.GetText(true), a.loginMsg.GetText(true), p}
		})
		s := <-ch
		return s[0], s[1], s[2]
	}
	typeText := func(s string) {
		for _, r := range s {
			screen.InjectKey(tcell.KeyRune, r, tcell.ModNone)
		}
	}
	waitFor := func(what string, ok func(header, msg, page string) bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			h, m, p := uiState()
			if ok(h, m, p) {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s; header=%q msg=%q page=%q", what, h, m, p)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}

	waitFor("login page", func(_, _, p string) bool { return p == "login" })
	typeText("bob")
	screen.InjectKey(tcell.KeyTab, 0, tcell.ModNone)
	typeText("12")                                   // too short: server answers 400
	screen.InjectKey(tcell.KeyTab, 0, tcell.ModNone) // Login button
	screen.InjectKey(tcell.KeyTab, 0, tcell.ModNone) // Register button
	screen.InjectKey(tcell.KeyEnter, 0, tcell.ModNone)
	waitFor("validation error", func(_, m, p string) bool {
		return p == "login" && strings.Contains(m, "password must be 6-72 characters")
	})

	screen.InjectKey(tcell.KeyBacktab, 0, tcell.ModNone) // Login button
	screen.InjectKey(tcell.KeyBacktab, 0, tcell.ModNone) // Password field
	typeText("3456")
	screen.InjectKey(tcell.KeyTab, 0, tcell.ModNone)
	screen.InjectKey(tcell.KeyTab, 0, tcell.ModNone)
	screen.InjectKey(tcell.KeyEnter, 0, tcell.ModNone)
	waitFor("signed in", func(h, _, p string) bool {
		return strings.Contains(h, "signed in as bob") && p == "browse"
	})
}

// anyUser is the user lookup for tests that do not exercise the deleted-user check.
func anyUser(context.Context, int64) (bool, error) { return true, nil }

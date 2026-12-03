package client

import (
	"context"
	"mangahub/internal/controller/catalogrpc"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"

	"mangahub/internal/model/catalog"
)

func startSeededCatalog(t *testing.T) (addr string, stop func()) {
	t.Helper()
	db, err := catalog.OpenDB(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := catalog.Seed(context.Background(), db, "../../../data/manga_seed.json"); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gs := catalogrpc.NewGRPCServer(db)
	go gs.Serve(ln)
	t.Cleanup(gs.Stop)
	return ln.Addr().String(), gs.Stop
}

// browseState is read on the UI goroutine, as the app itself must.
type browseState struct {
	page, msg, details string
	items              []string
}

func readBrowse(a *App) browseState {
	ch := make(chan browseState, 1)
	a.app.QueueUpdate(func() {
		b := &a.browse
		s := browseState{msg: b.msg.GetText(true), details: b.details.GetText(true)}
		s.page, _ = a.pages.GetFrontPage()
		for i := 0; i < b.list.GetItemCount(); i++ {
			main, _ := b.list.GetItemText(i)
			s.items = append(s.items, main)
		}
		ch <- s
	})
	return <-ch
}

// TestBrowseFlow drives the real tview app against the real backend and
// catalog: sign in, see the catalog, search, select, no results, catalog down.
func TestBrowseFlow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, stopCatalog := startSeededCatalog(t)
	srv := newBackendWithCatalog(t, catalogAddr)
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	screen.SetSize(120, 40)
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

	typeText := func(s string) {
		for _, r := range s {
			screen.InjectKey(tcell.KeyRune, r, tcell.ModNone)
		}
	}
	key := func(k tcell.Key) { screen.InjectKey(k, 0, tcell.ModNone) }
	waitFor := func(what string, ok func(browseState) bool) browseState {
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

	waitFor("login page", func(s browseState) bool { return s.page == "login" })
	typeText("carol")
	key(tcell.KeyTab)
	typeText("secret123")
	key(tcell.KeyTab) // Login button
	key(tcell.KeyTab) // Register button
	key(tcell.KeyEnter)
	waitFor("whole catalog after sign-in", func(s browseState) bool {
		return s.page == "browse" && len(s.items) >= 30
	})

	typeText("death")
	key(tcell.KeyEnter)
	s := waitFor("search result", func(s browseState) bool { return len(s.items) == 1 })
	if s.items[0] != "Death Note" {
		t.Fatalf("search death: items %v, want [Death Note]", s.items)
	}
	for _, want := range []string{"Death Note", "Tsugumi Ohba", "mystery, drama, supernatural", "completed", "108", "A student finds a notebook"} {
		if !strings.Contains(s.details, want) {
			t.Errorf("details panel %q lacks %q", s.details, want)
		}
	}

	key(tcell.KeyTab)   // focus the result list
	key(tcell.KeyEnter) // reload via GET /api/manga/:id
	waitFor("details reload", func(s browseState) bool { return s.msg == "Details loaded: Death Note" })

	key(tcell.KeyTab)   // back to the search field
	key(tcell.KeyCtrlU) // clear it
	typeText("zzzz")
	key(tcell.KeyEnter)
	waitFor("no results", func(s browseState) bool {
		return len(s.items) == 1 && s.items[0] == "No manga found" && s.msg == `No results for "zzzz".`
	})

	stopCatalog()
	start := time.Now()
	key(tcell.KeyEnter)
	waitFor("catalog unavailable", func(s browseState) bool {
		return s.msg == "Search failed: Catalog service unavailable" && len(s.items) == 0 && s.details == ""
	})
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("catalog-down error took %v, want a bounded reply", elapsed)
	}
}

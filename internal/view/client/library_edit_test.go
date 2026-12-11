package client

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// newGrowingLibraryBackend fakes GET /api/library: the first call returns
// One and Two; later calls also return Fresh at the top, as if another session
// added a manga before this client reloaded.
func newGrowingLibraryBackend(t *testing.T) *httptest.Server {
	t.Helper()
	var calls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"status":"ok","catalog":"up"}`))
	})
	mux.HandleFunc("/api/library", func(w http.ResponseWriter, r *http.Request) {
		items := `{"manga_id":"one","title":"One","total_chapters":50,"status":"reading","current_chapter":1,"version":1},` +
			`{"manga_id":"two","title":"Two","total_chapters":50,"status":"reading","current_chapter":2,"version":1}`
		if calls.Add(1) > 1 {
			items = `{"manga_id":"fresh","title":"Fresh","total_chapters":50,"status":"plan_to_read","current_chapter":0,"version":1},` + items
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"items":[` + items + `]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// startEditSim opens My Library with One and Two and puts focus on the list.
func startEditSim(t *testing.T) simApp {
	t.Helper()
	s := startSim(t, newGrowingLibraryBackend(t).URL, noTCP)
	s.app.QueueUpdateDraw(func() {
		s.token = "test-token"
		s.pages.SwitchToPage("library")
		s.loadLibrary()
		s.app.SetFocus(s.library.list)
	})
	s.waitFor(t, "library with One and Two", func(st libraryState) bool { return len(st.rows) == 2 })
	return s
}

// selected returns the manga ID Save would write to and whether the form
// focus is on the Chapter field.
func (s simApp) selected() (mangaID string, onChapter bool) {
	type sel struct {
		id string
		ok bool
	}
	ch := make(chan sel, 1)
	s.app.QueueUpdate(func() {
		l := &s.library
		var id string
		if i := l.list.GetCurrentItem(); i >= 0 && i < len(l.state.items) {
			id = l.state.items[i].MangaID
		}
		ch <- sel{id, s.app.GetFocus() == l.form.GetFormItemByLabel("Chapter").(*tview.InputField)}
	})
	r := <-ch
	return r.id, r.ok
}

// BUG-LIB-1: a reload while the user edits Two (for example after a TCP
// reconnect) inserts a row above it; Save must still target Two, not the row
// that moved into its old index.
func TestReloadWhileEditingKeepsSelectedManga(t *testing.T) {
	s := startEditSim(t)
	s.key(tcell.KeyDown)
	s.key(tcell.KeyEnter)
	s.waitFor(t, "Two in details", func(st libraryState) bool { return strings.Contains(st.details, "Two") })

	s.app.QueueUpdateDraw(s.loadLibrary)
	st := s.waitFor(t, "reload with Fresh", func(st libraryState) bool { return len(st.rows) == 3 })
	if id, _ := s.selected(); id != "two" || !strings.Contains(st.details, "Two") {
		t.Fatalf("after reload Save targets %q, details %q; want two", id, st.details)
	}
}

// Reopening Update Chapter starts at the Chapter field even if the last edit
// ended on the Save button.
func TestEditFormReopensAtChapter(t *testing.T) {
	s := startEditSim(t)
	waitChapter := func(what string, want bool) {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, on := s.selected(); on == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: focus on Chapter is not %v", what, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	s.key(tcell.KeyEnter)
	waitChapter("first open", true)
	s.key(tcell.KeyTab) // Status
	s.key(tcell.KeyTab) // Save
	waitChapter("moved to Save", false)
	s.key(tcell.KeyEscape)
	s.key(tcell.KeyEnter)
	waitChapter("reopened form", true)
}

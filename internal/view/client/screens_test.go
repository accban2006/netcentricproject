package client

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
)

// screenText returns what the simulated terminal shows, one string per row.
func (s simApp) screenText() string {
	ch := make(chan string, 1)
	// GetContents returns the screen's own buffer, so copy it on the event
	// loop, the goroutine that draws into it.
	s.app.QueueUpdate(func() {
		cells, w, h := s.screen.GetContents()
		var b strings.Builder
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				if r := cells[y*w+x].Runes; len(r) > 0 {
					b.WriteRune(r[0])
				} else {
					b.WriteByte(' ')
				}
			}
			b.WriteByte('\n')
		}
		ch <- b.String()
	})
	return <-ch
}

// waitScreen polls the rendered terminal until it shows every string in want.
func (s simApp) waitScreen(t *testing.T, what string, want ...string) string {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		text := s.screenText()
		missing := ""
		for _, w := range want {
			if !strings.Contains(text, w) {
				missing = w
				break
			}
		}
		if missing == "" {
			return text
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: screen never showed %q; screen:\n%s", what, missing, text)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestEveryScreenRendersWithKeyboard walks all required screens (PDF p.3-4)
// with keys only, against the real backend (HTTP, TCP, UDP, WS) and catalog,
// and checks what the terminal actually shows: panel titles, header, status
// bar and footer on every screen. Set MANGAHUB_SCREENS=<file> to save the
// rendered screens as text.
func TestEveryScreenRendersWithKeyboard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, udpAddr := startNotifyBackend(t, catalogAddr)
	a := startSimUDP(t, base, tcpAddr, udpAddr)

	var dump strings.Builder
	shot := func(name string, want ...string) {
		t.Helper()
		// Header, status bar and footer are on every screen.
		want = append(want, "MangaHub", "HTTP: ", "F1 Help  F2 Browse  F3 Library  F4 Chat  F5 Alerts  Esc Back  Ctrl+Q Quit")
		dump.WriteString("=== ")
		dump.WriteString(name)
		dump.WriteString(" ===\n")
		dump.WriteString(a.waitScreen(t, name, want...))
	}

	shot("Login / Register", "Login / Register", "Username", "Password", "not signed in",
		"TCP: off  UDP: off  WS: off")
	a.signIn(t, "uma", "secret123", true)
	shot("Manga Browser", "Search (Enter to search, Tab to results)", "Manga", "Details",
		"signed in as uma", "result(s).", "TCP: connected", "UDP: subscribed", "WS: connected")

	a.key(tcell.KeyTab) // result list
	a.key(tcell.KeyEnter)
	shot("Manga Details", "Details loaded:", "Author:", "Genres:", "Chapters:")

	a.typeText("a")
	shot("Add to Library", "to your library.")
	a.typeText("a") // the same manga again: the backend answers 409
	shot("Add to Library (duplicate)", "Add failed: manga already in your library")

	a.key(tcell.KeyF3)
	shot("My Library", "My Library (Enter to edit)", "Update Chapter (Esc to list)", "1 manga.", "plan_to_read  ch 0/")
	formFocused := func() bool {
		ch := make(chan bool, 1)
		a.app.QueueUpdate(func() { ch <- a.library.form.HasFocus() })
		return <-ch
	}
	a.key(tcell.KeyEnter)
	a.waitFor(t, "form focused", func(libraryState) bool { return formFocused() })
	shot("Update Chapter", "Chapter", "Status", "Save")
	a.key(tcell.KeyEscape) // form -> list
	a.waitFor(t, "list focused", func(libraryState) bool { return !formFocused() })
	a.key(tcell.KeyEscape) // list -> browser
	a.waitFor(t, "back to browser", func(st libraryState) bool { return st.page == "browse" })

	a.key(tcell.KeyF4)
	shot("Discussion", "Discussion (WebSocket)", "#general", "Room", "Message", "joined #general")

	a.key(tcell.KeyF5)
	shot("Notifications", "Notifications (UDP, newest first)", "New-chapter alerts: on")

	a.key(tcell.KeyF1)
	shot("Connection Status / Help", "Connection Status / Help", "Connection status (live)",
		"TCP: connected", "UDP: subscribed", "WS: connected", "Ctrl+Q  Quit")
	a.key(tcell.KeyEnd) // the page is taller than 25 rows and must scroll
	shot("Connection Status / Help (scrolled)", "WS       chat at")
	a.key(tcell.KeyEscape)
	a.waitFor(t, "Esc from help", func(st libraryState) bool { return st.page == "browse" })

	if path := os.Getenv("MANGAHUB_SCREENS"); path != "" {
		if err := os.WriteFile(path, []byte(dump.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// When the backend goes away after sign-in, My Library shows a short error
// instead of hanging or crashing.
func TestLibraryLoadFailureShown(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := newBackend(t)
	a := startSim(t, srv.URL, noTCP)
	a.waitFor(t, "login page", func(st libraryState) bool { return st.page == "login" })
	a.typeText("vic")
	a.key(tcell.KeyTab)
	a.typeText("secret123")
	a.key(tcell.KeyTab)
	a.key(tcell.KeyTab)
	a.key(tcell.KeyEnter)
	a.waitFor(t, "signed in", func(st libraryState) bool { return st.page == "browse" })
	srv.Close()

	a.key(tcell.KeyF3)
	a.waitFor(t, "library error", func(st libraryState) bool {
		return st.page == "library" && st.msg == "Library failed: server unreachable"
	})
}

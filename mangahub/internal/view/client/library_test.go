package client

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
)

type simApp struct {
	*App
	screen tcell.SimulationScreen
}

func startSim(t *testing.T, backendURL, tcpAddr string) simApp {
	t.Helper()
	return startSimUDP(t, backendURL, tcpAddr, noUDP)
}

func startSimUDP(t *testing.T, backendURL, tcpAddr, udpAddr string) simApp {
	t.Helper()
	return startSimSlot(t, backendURL, tcpAddr, udpAddr, "")
}

// startSimSlot starts an app that keeps its sign-in under slot, like a ttyd tab.
func startSimSlot(t *testing.T, backendURL, tcpAddr, udpAddr, slot string) simApp {
	t.Helper()
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	screen.SetSize(120, 40)
	a := New(backendURL, tcpAddr, udpAddr)
	// Apps in one test share settings (a restart); other tests never see them.
	settings := filepath.Join(testConfigRoot, t.Name())
	a.local.root = func() (string, error) { return settings, nil }
	// Registered before the quit cleanup so it runs after it; go test -count=N reuses t.Name().
	t.Cleanup(func() { os.RemoveAll(settings) })
	a.KeepSignIn(slot)
	a.app.SetScreen(screen)
	done := make(chan error, 1)
	go func() { done <- a.Run() }()
	t.Cleanup(func() {
		a.quit()
		if err := <-done; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	return simApp{a, screen}
}

func (s simApp) typeText(text string) {
	for _, r := range text {
		s.screen.InjectKey(tcell.KeyRune, r, tcell.ModNone)
	}
}

func (s simApp) key(k tcell.Key) { s.screen.InjectKey(k, 0, tcell.ModNone) }

type libraryState struct {
	page, tcp, msg, details string
	rows                    []string // "main | secondary"
}

func (s simApp) state() libraryState {
	ch := make(chan libraryState, 1)
	s.app.QueueUpdate(func() {
		l := &s.library
		st := libraryState{tcp: s.tcpState, msg: l.msg.GetText(true), details: l.details.GetText(true)}
		st.page, _ = s.pages.GetFrontPage()
		for i := 0; i < l.list.GetItemCount(); i++ {
			main, second := l.list.GetItemText(i)
			st.rows = append(st.rows, main+" | "+second)
		}
		ch <- st
	})
	return <-ch
}

func (s simApp) waitFor(t *testing.T, what string, ok func(libraryState) bool) libraryState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := s.state()
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; state=%+v", what, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s simApp) signIn(t *testing.T, user, pass string, register bool) {
	t.Helper()
	s.waitFor(t, "login page", func(st libraryState) bool { return st.page == "login" })
	s.typeText(user)
	s.key(tcell.KeyTab)
	s.typeText(pass)
	s.key(tcell.KeyTab) // Login button
	if register {
		s.key(tcell.KeyTab) // Register button
	}
	s.key(tcell.KeyEnter)
	s.waitFor(t, user+" signed in with TCP session", func(st libraryState) bool {
		return st.page == "browse" && st.tcp == "connected"
	})
}

// TestProgressSyncBetweenTwoTUIs is the F03 demo: TUI A and TUI B under one
// account, A saves a chapter, B's library row changes without any refresh,
// and A does not receive its own change back as a sync event.
func TestProgressSyncBetweenTwoTUIs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, catalogAddr)
	a := startSim(t, srv.URL, tcpAddr)
	b := startSim(t, srv.URL, tcpAddr)
	a.signIn(t, "dave", "secret123", true)
	b.signIn(t, "dave", "secret123", false)

	// A: search, focus the result list, press a to add Death Note.
	a.typeText("death")
	a.key(tcell.KeyEnter)
	waitBrowse(t, a.App, "search result", func(s browseState) bool { return len(s.items) == 1 })
	a.key(tcell.KeyTab)
	a.typeText("a")
	waitBrowse(t, a.App, "added", func(s browseState) bool { return strings.HasPrefix(s.msg, "Added Death Note") })

	// B opens My Library and sees the new row.
	b.key(tcell.KeyF3)
	b.waitFor(t, "B library row", func(st libraryState) bool {
		return st.page == "library" && len(st.rows) == 1 && st.rows[0] == "Death Note | plan_to_read  ch 0/108  v1"
	})

	// A: F3, Enter on the row opens the form; set chapter 25, status reading, Save.
	a.key(tcell.KeyF3)
	a.waitFor(t, "A library row", func(st libraryState) bool { return len(st.rows) == 1 })
	a.key(tcell.KeyEnter)
	a.key(tcell.KeyCtrlU)
	a.typeText("25")
	a.key(tcell.KeyTab)   // Status drop-down
	a.key(tcell.KeyEnter) // open it on plan_to_read
	a.key(tcell.KeyDown)  // reading
	a.key(tcell.KeyEnter)
	a.key(tcell.KeyTab) // Save
	a.key(tcell.KeyEnter)
	a.waitFor(t, "A saved", func(st libraryState) bool {
		return st.msg == "Saved Death Note: chapter 25, reading (v2)." && st.rows[0] == "Death Note | reading  ch 25/108  v2"
	})

	st := b.waitFor(t, "B synced over TCP", func(st libraryState) bool {
		return len(st.rows) == 1 && st.rows[0] == "Death Note | reading  ch 25/108  v2"
	})
	if !strings.HasPrefix(st.msg, "Synced from another session") || !strings.Contains(st.details, "Chapter:   25 of 108") {
		t.Errorf("B message %q / details %q do not show the synced change", st.msg, st.details)
	}

	// A chapter above the total is rejected and changes nothing on either side.
	a.key(tcell.KeyBacktab) // Status
	a.key(tcell.KeyBacktab) // Chapter
	a.key(tcell.KeyCtrlU)
	a.typeText("999")
	a.key(tcell.KeyTab)
	a.key(tcell.KeyTab)
	a.key(tcell.KeyEnter)
	a.waitFor(t, "A rejected", func(st libraryState) bool {
		return st.msg == "Save failed: current_chapter must be between 0 and 108"
	})
	time.Sleep(300 * time.Millisecond)
	if st := a.state(); strings.HasPrefix(st.msg, "Synced") {
		t.Errorf("A received its own change back: %q", st.msg)
	}
	if st := b.state(); st.rows[0] != "Death Note | reading  ch 25/108  v2" {
		t.Errorf("B changed after a rejected update: %v", st.rows)
	}
}

// When the backend's TCP listener is gone the status bar says so and the app
// keeps working over HTTP.
func TestTCPDisconnectShownInStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv := newBackend(t)
	a := startSim(t, srv.URL, noTCP)
	a.waitFor(t, "login page", func(st libraryState) bool { return st.page == "login" })
	a.typeText("erin")
	a.key(tcell.KeyTab)
	a.typeText("secret123")
	a.key(tcell.KeyTab)
	a.key(tcell.KeyTab)
	a.key(tcell.KeyEnter)
	a.waitFor(t, "TCP disconnected", func(st libraryState) bool {
		return st.page == "browse" && strings.HasPrefix(st.tcp, "disconnected (server unreachable, retry in")
	})
}

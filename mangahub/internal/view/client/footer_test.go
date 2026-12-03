package client

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
)

// click presses and releases the left button at (x, y).
func (s simApp) click(x, y int) {
	s.screen.InjectMouse(x, y, tcell.Button1, tcell.ModNone)
	s.screen.InjectMouse(x, y, tcell.ButtonNone, tcell.ModNone)
}

// clickFooter clicks the middle of a footer label (the footer is the last row).
func (s simApp) clickFooter(t *testing.T, label string) {
	t.Helper()
	text := s.footerText()
	i := strings.Index(text, label)
	if i < 0 {
		t.Fatalf("footer %q has no label %q", text, label)
	}
	_, h := s.screen.Size()
	s.click(i+len(label)/2, h-1)
}

func (s simApp) footerText() string {
	cells, w, h := s.screen.GetContents()
	var b strings.Builder
	for _, c := range cells[(h-1)*w:] {
		b.WriteString(string(c.Runes))
	}
	return b.String()
}

func TestFooterClickSwitchesPage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, catalogAddr)
	a := startSim(t, srv.URL, tcpAddr)
	a.signIn(t, "erin", "secret123", true)
	a.waitFor(t, "browser", func(st libraryState) bool { return st.page == "browse" })

	for _, step := range []struct{ label, page string }{
		{"F1 Help", "help"}, {"F3 Library", "library"}, {"F4 Chat", "chat"},
		{"F5 Alerts", "alerts"}, {"F2 Browse", "browse"}, {"F1 Help", "help"}, {"Esc Back", "browse"},
	} {
		a.clickFooter(t, step.label)
		a.waitFor(t, "click "+step.label, func(st libraryState) bool { return st.page == step.page })
	}

	// A click on the gap between labels does nothing, and focus stays on the page.
	a.clickFooter(t, "F1 Help")
	a.waitFor(t, "help", func(st libraryState) bool { return st.page == "help" })
	_, h := a.screen.Size()
	a.click(len("F1 Help"), h-1) // first gap column
	a.waitFor(t, "still help", func(st libraryState) bool { return st.page == "help" })
	focus := make(chan bool, 1)
	a.app.QueueUpdate(func() { focus <- a.app.GetFocus() == a.help })
	if !<-focus {
		t.Fatal("clicking the footer moved focus off the help page")
	}
}

func TestFooterKeyAt(t *testing.T) {
	for _, tc := range []struct {
		col  int
		key  tcell.Key
		want bool
	}{
		{0, tcell.KeyF1, true}, {6, tcell.KeyF1, true}, {7, 0, false}, {8, 0, false},
		{9, tcell.KeyF2, true}, {-1, 0, false}, {1000, 0, false},
	} {
		k, ok := footerKeyAt(tc.col)
		if ok != tc.want || k != tc.key {
			t.Errorf("footerKeyAt(%d) = %v, %v; want %v, %v", tc.col, k, ok, tc.key, tc.want)
		}
	}
}

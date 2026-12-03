package client

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
)

func (s simApp) loginText() (header, msg string) {
	ch := make(chan [2]string, 1)
	s.app.QueueUpdate(func() { ch <- [2]string{s.header.GetText(true), s.loginMsg.GetText(true)} })
	r := <-ch
	return r[0], r[1]
}

// A browser reload starts a new TUI process on the same slot: it comes back
// signed in without typing. Ctrl+Q signs out for good, other slots never see
// the account, and a token the backend rejects shows the login page.
func TestSignInSurvivesReloadUntilQuit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, catalogAddr)

	a := startSimSlot(t, srv.URL, tcpAddr, noUDP, "tab")
	a.signIn(t, "rhea", "secret123", true)
	a.quit() // tab closed or reloaded: the process ends without Ctrl+Q

	b := startSimSlot(t, srv.URL, tcpAddr, noUDP, "tab")
	b.waitFor(t, "restored after reload", func(st libraryState) bool { return st.page == "browse" && st.tcp == "connected" })
	if h, _ := b.loginText(); !strings.Contains(h, "signed in as rhea") {
		t.Fatalf("header = %q, want signed in as rhea", h)
	}

	other := startSimSlot(t, srv.URL, tcpAddr, noUDP, "tab 2")
	other.waitFor(t, "other slot starts signed out", func(st libraryState) bool { return st.page == "login" })

	b.key(tcell.KeyCtrlQ)
	c := startSimSlot(t, srv.URL, tcpAddr, noUDP, "tab")
	c.waitFor(t, "signed out after Ctrl+Q", func(st libraryState) bool { return st.page == "login" })

	// A backend restarted with a new JWT secret rejects the saved token.
	if err := c.local.SaveSignIn("tab", savedSignIn{"rhea", "not-a-valid-jwt"}); err != nil {
		t.Fatal(err)
	}
	c.quit()
	d := startSimSlot(t, srv.URL, tcpAddr, noUDP, "tab")
	d.waitFor(t, "rejected token shows login", func(st libraryState) bool {
		_, msg := d.loginText()
		return st.page == "login" && strings.Contains(msg, "Session not restored")
	})
}

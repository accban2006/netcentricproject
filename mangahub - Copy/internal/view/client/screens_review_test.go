package client

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
)

// statusRow returns the rendered status bar: the row starting with " HTTP: "
// and the row below it (TCP, UDP, WS), joined by " / ".
func statusRow(screen string) string {
	rows := strings.Split(screen, "\n")
	for i, row := range rows {
		if strings.HasPrefix(row, " HTTP: ") && i+1 < len(rows) {
			return row + " / " + rows[i+1]
		}
	}
	return ""
}

// waitStatusRow polls until the status bar row contains want, up to wait.
func (s simApp) waitStatusRow(t *testing.T, want string, wait time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		row := statusRow(s.screenText())
		if strings.Contains(row, want) || time.Now().After(deadline) {
			return row
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func startReviewStack(t *testing.T) (simApp, func()) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	catalogAddr, stopCatalog := startSeededCatalog(t)
	base, tcpAddr, udpAddr := startNotifyBackend(t, catalogAddr)
	a := startSimUDP(t, base, tcpAddr, udpAddr)
	a.signIn(t, "rita", "secret123", true)
	a.waitScreen(t, "all connected", "UDP: subscribed", "WS: connected")
	return a, stopCatalog
}

// The F1 live block must show the protocol states themselves (inside the
// panel, not only in the status bar) and follow a state change.
func TestReviewHelpLiveBlockFollowsState(t *testing.T) {
	a, _ := startReviewStack(t)
	a.key(tcell.KeyF1)
	a.waitScreen(t, "F1 live block", "║  TCP: connected", "║  UDP: subscribed", "║  WS: connected")

	a.key(tcell.KeyF5)
	a.typeText("s") // alerts off -> UDP unsubscribe
	a.waitScreen(t, "alerts off", "New-chapter alerts: off")
	a.key(tcell.KeyF1)
	a.waitScreen(t, "F1 after unsubscribe", "║  UDP: not subscribed")
}

// A background renderStatus (health poll every 5 s) must not jump the F1
// page back to the top while the user is reading further down.
func TestReviewHelpScrollKeptOnStatusUpdate(t *testing.T) {
	a, _ := startReviewStack(t)
	a.key(tcell.KeyF1)
	a.waitScreen(t, "F1", "Connection status (live)")
	for i := 0; i < 10; i++ {
		a.key(tcell.KeyDown)
	}
	a.waitFor(t, "scrolled", func(libraryState) bool { return !strings.Contains(a.screenText(), "Connection status (live)") })
	a.ui(a.renderStatus) // what pollHealth and the protocol loops do
	time.Sleep(100 * time.Millisecond)
	if strings.Contains(a.screenText(), "Connection status (live)") {
		t.Fatal("F1 page scrolled back to the top after renderStatus")
	}
}

// F04 demo state: after pressing s on Notifications the status bar still
// shows every protocol at 80 columns.
func TestReviewStatusBarFitsWhenUnsubscribed(t *testing.T) {
	a, _ := startReviewStack(t)
	a.key(tcell.KeyF5)
	a.typeText("s")
	row := a.waitStatusRow(t, "UDP: not subscribed", 5*time.Second)
	if !strings.Contains(row, "UDP: not subscribed") || !strings.Contains(row, "WS: connected") {
		t.Fatalf("status bar cut at 80 columns: %q", row)
	}
}

// F06 demo state: catalog stopped. The status bar must still show WS.
func TestReviewStatusBarFitsWhenCatalogDown(t *testing.T) {
	a, stopCatalog := startReviewStack(t)
	stopCatalog()
	row := a.waitStatusRow(t, "Catalog: unavailable", 3*healthInterval)
	if !strings.Contains(row, "Catalog: unavailable") || !strings.Contains(row, "WS: connected") {
		t.Fatalf("status bar cut at 80 columns: %q", row)
	}
}

// First visit to My Library with an empty library: the hint must fit 80 columns.
func TestReviewEmptyLibraryHintFits(t *testing.T) {
	a, _ := startReviewStack(t)
	a.key(tcell.KeyF3)
	a.waitScreen(t, "empty library hint", "Your library is empty.")
	text := a.screenText()
	if !strings.Contains(text, "add the selected manga.") {
		for _, row := range strings.Split(text, "\n") {
			if strings.Contains(row, "Your library is empty.") {
				t.Fatalf("empty-library hint cut at 80 columns: %q", row)
			}
		}
	}
}

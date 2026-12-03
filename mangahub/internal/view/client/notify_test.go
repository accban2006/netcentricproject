package client

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/httpapi"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/udpnotify"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/protocol"
	"mangahub/internal/model/store"
)

const tuiAdminToken = "tui-admin-token-0123456789"

// startNotifyBackend runs the router, TCP hub and UDP notifier on loopback.
func startNotifyBackend(t *testing.T, catalogAddr string) (base, tcpAddr, udpAddr string) {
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
	tokens := auth.NewTokens("tui-notify-secret-0123456789", time.Hour, anyUser)
	hub := tcphub.New(tokens, time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go hub.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	notifier := udpnotify.New(conn, tokens)
	go notifier.Serve()
	t.Cleanup(func() { conn.Close() })
	srv := httptest.NewServer(httpapi.NewRouter(cc, st, tokens, hub, notifier, wshub.New(nil), tuiAdminToken))
	t.Cleanup(srv.Close)
	return srv.URL, ln.Addr().String(), conn.LocalAddr().String()
}

type alertState struct {
	page, udp, header, info string
	alerts                  []string
	unread                  int
}

func (s simApp) alertState() alertState {
	ch := make(chan alertState, 1)
	s.app.QueueUpdate(func() {
		st := alertState{udp: s.udpState, header: s.header.GetText(true), info: s.alerts.info.GetText(true), unread: s.alerts.feed.unread}
		st.page, _ = s.pages.GetFrontPage()
		for i := 0; i < s.alerts.list.GetItemCount(); i++ {
			main, _ := s.alerts.list.GetItemText(i)
			st.alerts = append(st.alerts, main)
		}
		ch <- st
	})
	return <-ch
}

func (s simApp) waitAlerts(t *testing.T, what string, ok func(alertState) bool) alertState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := s.alertState()
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; state=%+v", what, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func release(t *testing.T, base, token, mangaID, body string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, base+"/api/admin/manga/"+mangaID+"/release", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Admin-Token", tuiAdminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("release: HTTP %d", resp.StatusCode)
	}
}

// TestChapterAlertsInTUI is the F04 demo: TUIs A and B are subscribed, C has
// turned alerts off on the Notifications screen; a release reaches A and B
// in-app (list, header badge, My Library total) and never reaches C.
func TestChapterAlertsInTUI(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, udpAddr := startNotifyBackend(t, catalogAddr)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}
	adminTok, err := authenticate(ctx, client, base, "admin", "secret123", true)
	if err != nil {
		t.Fatal(err)
	}

	a, b, c := startSimUDP(t, base, tcpAddr, udpAddr), startSimUDP(t, base, tcpAddr, udpAddr), startSimUDP(t, base, tcpAddr, udpAddr)
	a.signIn(t, "anna", "secret123", true)
	b.signIn(t, "ben", "secret123", true)
	c.signIn(t, "cleo", "secret123", true)
	for name, s := range map[string]simApp{"A": a, "B": b, "C": c} {
		s.waitAlerts(t, name+" subscribed", func(st alertState) bool { return st.udp == "subscribed" })
	}
	c.key(tcell.KeyF5)
	c.typeText("s")
	c.waitAlerts(t, "C unsubscribed", func(st alertState) bool {
		return st.page == "alerts" && st.udp == "not subscribed" && strings.Contains(st.info, "alerts: off")
	})

	// A has the manga in its library, so its My Library row shows the new total.
	tokA, err := authenticate(ctx, client, base, "anna", "secret123", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := addToLibrary(ctx, client, base, tokA, "one-piece"); err != nil {
		t.Fatal(err)
	}
	a.key(tcell.KeyF3)
	a.waitFor(t, "A library row", func(s libraryState) bool { return len(s.rows) == 1 })

	release(t, base, adminTok, "one-piece", `{"chapter":1101}`)
	const want = "New chapter: One Piece - chapter 1101"
	for name, s := range map[string]simApp{"A": a, "B": b} {
		st := s.waitAlerts(t, name+" alert", func(st alertState) bool { return len(st.alerts) == 1 })
		if st.alerts[0] != want || st.unread != 1 || !strings.Contains(st.header, "1 new alert(s)") || !strings.Contains(st.header, "One Piece ch 1101") {
			t.Errorf("%s: alerts=%q unread=%d header=%q", name, st.alerts, st.unread, st.header)
		}
	}
	a.waitFor(t, "A library total 1101", func(s libraryState) bool { return strings.Contains(s.rows[0], "ch 0/1101") })

	time.Sleep(300 * time.Millisecond)
	if st := c.alertState(); len(st.alerts) != 0 {
		t.Fatalf("C turned alerts off but got %q", st.alerts)
	}

	// Opening Notifications clears the badge.
	b.key(tcell.KeyF5)
	b.waitAlerts(t, "B badge cleared", func(st alertState) bool {
		return st.page == "alerts" && st.unread == 0 && !strings.Contains(st.header, "new alert")
	})

	// C turns alerts back on and gets the next release.
	c.typeText("s")
	c.waitAlerts(t, "C subscribed again", func(st alertState) bool { return st.udp == "subscribed" })
	release(t, base, adminTok, "one-piece", `{"chapter":1102}`)
	c.waitAlerts(t, "C alert", func(st alertState) bool {
		return len(st.alerts) == 1 && st.alerts[0] == "New chapter: One Piece - chapter 1102"
	})
}

// testConfigRoot keeps saved settings out of the real user config dir.
var testConfigRoot string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mangahub-tui-config")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testConfigRoot = dir
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// Turning alerts off is remembered for the account after quitting the TUI,
// and turning them back on is remembered too.
func TestAlertsChoiceSurvivesRestart(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, udpAddr := startNotifyBackend(t, catalogAddr)

	a := startSimUDP(t, base, tcpAddr, udpAddr)
	a.signIn(t, "rita", "secret123", true)
	a.waitAlerts(t, "first start subscribed", func(st alertState) bool { return st.udp == "subscribed" })
	a.key(tcell.KeyF5)
	a.typeText("s")
	a.waitAlerts(t, "turned off", func(st alertState) bool { return st.udp == "not subscribed" })
	a.quit()

	b := startSimUDP(t, base, tcpAddr, udpAddr)
	b.signIn(t, "rita", "secret123", false)
	b.waitAlerts(t, "still off after restart", func(st alertState) bool {
		return st.udp == "not subscribed" && strings.Contains(st.info, "alerts: off")
	})
	// Another account keeps the default.
	other := startSimUDP(t, base, tcpAddr, udpAddr)
	other.signIn(t, "rito", "secret123", true)
	other.waitAlerts(t, "other user subscribed", func(st alertState) bool { return st.udp == "subscribed" })

	b.key(tcell.KeyF5)
	b.typeText("s")
	b.waitAlerts(t, "turned on", func(st alertState) bool { return st.udp == "subscribed" })
	b.quit()

	c := startSimUDP(t, base, tcpAddr, udpAddr)
	c.signIn(t, "rita", "secret123", false)
	c.waitAlerts(t, "on after second restart", func(st alertState) bool {
		return st.udp == "subscribed" && strings.Contains(st.info, "alerts: on")
	})
}

// With no backend on the UDP port the client shows it in the status bar and
// keeps running.
func TestUDPUnreachableShownInStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	srv, tcpAddr := startBackend(t, catalogAddr)
	dead, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := dead.LocalAddr().String()
	dead.Close()

	a := startSimUDP(t, srv.URL, tcpAddr, deadAddr)
	a.signIn(t, "erin", "secret123", true)
	// Windows hides ICMP port unreachable from Go, so the ack timeout reports it there.
	a.waitAlerts(t, "UDP unreachable", func(st alertState) bool {
		return st.udp == "no reply from server (retrying)" || st.udp == "server unreachable (retrying)"
	})
	a.key(tcell.KeyF5)
	a.waitAlerts(t, "Notifications page still works", func(st alertState) bool { return st.page == "alerts" })
}

// appGoroutines counts goroutines inside any *App method (network loops,
// HTTP workers, the event loop itself).
func appGoroutines() int {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	return strings.Count(string(buf), "mangahub/internal/tui.(*App).")
}

// Ctrl+Q while alerts keep arriving: every App goroutine must end and the
// backend must be told to unsubscribe. Before quit existed, a goroutine in
// the middle of QueueUpdateDraw when the event loop stopped blocked forever.
func TestQuitWhileAlertsArriveLeavesNoGoroutines(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, _ := startNotifyBackend(t, catalogAddr)
	s, conn := startOwnNotifier(t, "127.0.0.1:0")
	for round := 0; round < 10; round++ {
		before := appGoroutines()
		a := startSimUDP(t, base, tcpAddr, conn.LocalAddr().String())
		a.signIn(t, fmt.Sprintf("quitter%d", round), "secret123", true)
		a.waitAlerts(t, "subscribed", func(st alertState) bool { return st.udp == "subscribed" })

		stop, flooding := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(flooding)
			for ch := 1101; ; ch++ {
				select {
				case <-stop:
					return
				case <-time.After(time.Millisecond):
				}
				if _, err := s.Broadcast(protocol.NewChapter{MangaID: "one-piece", Chapter: ch}); err != nil {
					return
				}
			}
		}()
		a.waitAlerts(t, "alerts arriving", func(st alertState) bool { return len(st.alerts) > 5 })
		a.screen.InjectKey(tcell.KeyCtrlQ, 0, tcell.ModNone)
		<-a.ctx.Done()
		deadline := time.Now().Add(5 * time.Second)
		for appGoroutines() > before {
			if time.Now().After(deadline) {
				t.Fatalf("round %d: %d App goroutine(s) still running 5s after Ctrl+Q", round, appGoroutines()-before)
			}
			time.Sleep(50 * time.Millisecond)
		}
		close(stop)
		<-flooding
		if sent, err := subscribersAfterQuit(s); err != nil || sent != 0 {
			t.Fatalf("round %d: after quit the notifier still has %d subscriber(s) (%v), want 0", round, sent, err)
		}
	}
}

// subscribersAfterQuit waits up to 2 s for the server to read the client's
// last unsubscribe datagram, which can still be queued when the client's
// goroutine has already returned. Broadcast's count is the subscriber count.
func subscribersAfterQuit(s *udpnotify.Server) (int, error) {
	deadline := time.Now().Add(2 * time.Second)
	for {
		sent, err := s.Broadcast(protocol.NewChapter{MangaID: "one-piece", Chapter: 99999})
		if err != nil || sent == 0 || time.Now().After(deadline) {
			return sent, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

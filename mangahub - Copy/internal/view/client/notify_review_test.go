package client

import (
	"fmt"
	"net"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/udpnotify"
	"mangahub/internal/model/protocol"
)

// startOwnNotifier runs a UDP notifier this test controls, on addr
// ("127.0.0.1:0" for a fresh port). It accepts JWTs from startNotifyBackend.
func startOwnNotifier(t *testing.T, addr string) (*udpnotify.Server, *net.UDPConn) {
	t.Helper()
	ua, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenUDP("udp", ua)
	if err != nil {
		t.Fatal(err)
	}
	s := udpnotify.New(conn, auth.NewTokens("tui-notify-secret-0123456789", time.Hour, anyUser))
	go s.Serve()
	t.Cleanup(func() { conn.Close() })
	return s, conn
}

// waitSubscribers broadcasts until the notifier has want live subscribers.
func waitSubscribers(t *testing.T, s *udpnotify.Server, ev protocol.NewChapter, want int, wait time.Duration) {
	t.Helper()
	deadline := time.Now().Add(wait)
	for {
		sent, err := s.Broadcast(ev)
		if err != nil {
			t.Fatal(err)
		}
		if sent == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("notifier has %d subscriber(s) after %v, want %d", sent, wait, want)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// Subscriptions live in the backend's RAM. After the UDP listener restarts on
// the same port, the TUI's periodic refresh must register it again by itself.
func TestReviewTUIResubscribesAfterBackendRestart(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, _ := startNotifyBackend(t, catalogAddr)
	first, conn := startOwnNotifier(t, "127.0.0.1:0")
	udpAddr := conn.LocalAddr().String()

	a := startSimUDP(t, base, tcpAddr, udpAddr)
	a.signIn(t, "rita", "secret123", true)
	a.waitAlerts(t, "subscribed", func(st alertState) bool { return st.udp == "subscribed" })
	waitSubscribers(t, first, protocol.NewChapter{MangaID: "one-piece", Title: "One Piece", Chapter: 1101}, 1, time.Second)

	conn.Close() // backend restart: the new listener starts with no subscribers
	second, _ := startOwnNotifier(t, udpAddr)
	waitSubscribers(t, second, protocol.NewChapter{MangaID: "one-piece", Title: "One Piece", Chapter: 1102}, 1, udpRefresh+3*time.Second)
	a.waitAlerts(t, "alert from restarted listener", func(st alertState) bool {
		return len(st.alerts) > 0 && st.alerts[0] == "New chapter: One Piece - chapter 1102" && st.udp == "subscribed"
	})
}

// A burst of alerts must not freeze the UI: page switches still happen, and
// the list stays capped at maxAlerts.
func TestReviewTUIResponsiveDuringAlertFlood(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, _ := startNotifyBackend(t, catalogAddr)
	s, conn := startOwnNotifier(t, "127.0.0.1:0")

	a := startSimUDP(t, base, tcpAddr, conn.LocalAddr().String())
	a.signIn(t, "flo", "secret123", true)
	a.waitAlerts(t, "subscribed", func(st alertState) bool { return st.udp == "subscribed" })

	stop := make(chan struct{})
	flooding := make(chan struct{})
	go func() {
		defer close(flooding)
		for ch := 1101; ; ch++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.Broadcast(protocol.NewChapter{MangaID: "one-piece", Title: "One Piece", Chapter: ch}); err != nil {
				return
			}
			if ch%50 == 0 {
				time.Sleep(time.Millisecond) // let the OS buffer drain now and then
			}
		}
	}()
	defer func() { close(stop); <-flooding }()

	a.waitAlerts(t, "flood reaching the TUI", func(st alertState) bool { return len(st.alerts) > 0 })
	for _, step := range []struct {
		key  tcell.Key
		page string
	}{{tcell.KeyF1, "help"}, {tcell.KeyF5, "alerts"}, {tcell.KeyF2, "browse"}, {tcell.KeyF5, "alerts"}} {
		start := time.Now()
		a.key(step.key)
		a.waitAlerts(t, "page "+step.page+" during flood", func(st alertState) bool { return st.page == step.page })
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("switching to %s took %v during the flood", step.page, d)
		}
	}
	if st := a.alertState(); len(st.alerts) > maxAlerts {
		t.Fatalf("alert list has %d items, want at most %d", len(st.alerts), maxAlerts)
	}
}

// udpFrame reports whether goroutine stack g is running readDatagrams or
// watchChapters (a frame has "(" after the name; "created by" lines do not).
func udpFrame(g string) bool {
	return strings.Contains(g, "tui.(*App).readDatagrams(") || strings.Contains(g, "tui.(*App).watchChapters(")
}

// countUDPGoroutines counts goroutines running the TUI's UDP loops.
func countUDPGoroutines() int {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	n := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if udpFrame(g) {
			n++
		}
	}
	return n
}

// When Run returns, the UDP goroutines stop and the server is told to
// unsubscribe, even if alerts are still arriving at that moment
// (CLAUDE.md §3: every goroutine has a stop condition).
func TestReviewUDPGoroutinesStopAfterRun(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, _ := startNotifyBackend(t, catalogAddr)
	s, conn := startOwnNotifier(t, "127.0.0.1:0")
	// The race is with an alert in flight while the event loop exits, so try several rounds.
	for round := 0; round < 10; round++ {
		t.Run(fmt.Sprintf("round%d", round), func(t *testing.T) {
			before := countUDPGoroutines()

			a := startSimUDP(t, base, tcpAddr, conn.LocalAddr().String())
			a.signIn(t, fmt.Sprintf("gus%d", round), "secret123", true)
			a.waitAlerts(t, "subscribed", func(st alertState) bool { return st.udp == "subscribed" })

			stop := make(chan struct{})
			flooding := make(chan struct{})
			go func() {
				defer close(flooding)
				for ch := 1101; ; ch++ {
					select {
					case <-stop:
						return
					case <-time.After(time.Millisecond):
					}
					if _, err := s.Broadcast(protocol.NewChapter{MangaID: "one-piece", Title: "One Piece", Chapter: ch}); err != nil {
						return
					}
				}
			}()
			a.waitAlerts(t, "alerts arriving", func(st alertState) bool { return len(st.alerts) > 5 })
			a.app.Stop()
			<-a.ctx.Done() // Run has returned
			close(stop)
			<-flooding

			deadline := time.Now().Add(3 * time.Second)
			for {
				after := countUDPGoroutines()
				if after <= before {
					break
				}
				if time.Now().After(deadline) {
					buf := make([]byte, 1<<22)
					for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
						if udpFrame(g) {
							t.Logf("stuck goroutine:\n%s", g)
						}
					}
					t.Fatalf("%d UDP goroutine(s) still running 3s after Run returned", after-before)
				}
				time.Sleep(50 * time.Millisecond)
			}
			if sent, err := subscribersAfterQuit(s); err != nil || sent != 0 {
				t.Fatalf("after quit the notifier still has %d subscriber(s) (%v), want 0", sent, err)
			}
		})
	}
}

// Ctrl+Q pressed twice while alerts arrive: Run returns once, nothing hangs
// and no UDP goroutine is left (quit runs once; the second press is a no-op).
func TestReviewDoubleCtrlQWhileAlertsArrive(t *testing.T) {
	gin.SetMode(gin.TestMode)
	catalogAddr, _ := startSeededCatalog(t)
	base, tcpAddr, _ := startNotifyBackend(t, catalogAddr)
	s, conn := startOwnNotifier(t, "127.0.0.1:0")
	before := countUDPGoroutines()

	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	screen.SetSize(120, 40)
	app := New(base, tcpAddr, conn.LocalAddr().String())
	app.app.SetScreen(screen)
	done := make(chan error, 1)
	go func() { done <- app.Run() }()
	a := simApp{app, screen}
	a.signIn(t, "quinn", "secret123", true)
	a.waitAlerts(t, "subscribed", func(st alertState) bool { return st.udp == "subscribed" })

	stop := make(chan struct{})
	flooding := make(chan struct{})
	go func() {
		defer close(flooding)
		for ch := 1101; ; ch++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
			if _, err := s.Broadcast(protocol.NewChapter{MangaID: "one-piece", Title: "One Piece", Chapter: ch}); err != nil {
				return
			}
		}
	}()
	defer func() { close(stop); <-flooding }()
	a.waitAlerts(t, "alerts arriving", func(st alertState) bool { return len(st.alerts) > 5 })

	a.key(tcell.KeyCtrlQ)
	a.key(tcell.KeyCtrlQ)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return within 3s after Ctrl+Q twice")
	}
	deadline := time.Now().Add(3 * time.Second)
	for countUDPGoroutines() > before {
		if time.Now().After(deadline) {
			t.Fatalf("%d UDP goroutine(s) left after Ctrl+Q", countUDPGoroutines()-before)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

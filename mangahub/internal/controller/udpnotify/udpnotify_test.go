package udpnotify

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"mangahub/internal/controller/auth"
	"mangahub/internal/model/protocol"
)

func TestServeSurvivesDatagramAndStopsWithConn(t *testing.T) {
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- New(conn, testTokens).Serve() }()

	client, err := net.DialUDP("udp", nil, conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer client.Close()
	if _, err := client.Write([]byte(`{"type":"subscribe"}`)); err != nil {
		t.Fatalf("write: %v", err)
	}

	// The datagram must not stop the loop: Serve is still running here.
	select {
	case err := <-done:
		t.Fatalf("Serve returned early: %v", err)
	case <-time.After(200 * time.Millisecond):
	}

	conn.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v, want nil after conn close", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after conn close")
	}
}

var testTokens = auth.NewTokens("udp-test-secret-0123456789", time.Hour, anyUser)

func token(t *testing.T, userID int64) string {
	t.Helper()
	tok, err := testTokens.Issue(userID, fmt.Sprintf("user%d", userID))
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// startServer runs a Server on a loopback socket; ttl 0 keeps the default.
func startServer(t *testing.T, ttl time.Duration) (*Server, *net.UDPAddr) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	s := New(conn, testTokens)
	if ttl > 0 {
		s.ttl = ttl
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve() }()
	t.Cleanup(func() {
		conn.Close()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return s, conn.LocalAddr().(*net.UDPAddr)
}

type client struct {
	t    *testing.T
	conn *net.UDPConn
}

func dial(t *testing.T, srv *net.UDPAddr) client {
	t.Helper()
	conn, err := net.DialUDP("udp", nil, srv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return client{t, conn}
}

func (c client) send(v any) {
	c.t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.conn.Write(b); err != nil {
		c.t.Fatalf("write: %v", err)
	}
}

// recv returns the next datagram, or nil if none arrives within wait.
func (c client) recv(wait time.Duration) []byte {
	c.t.Helper()
	buf := make([]byte, readBuffer)
	if err := c.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		c.t.Fatal(err)
	}
	n, err := c.conn.Read(buf)
	if err != nil {
		return nil
	}
	return buf[:n]
}

func (c client) expectType(want string) []byte {
	c.t.Helper()
	b := c.recv(2 * time.Second)
	var msg protocol.UDPControl
	if b == nil || json.Unmarshal(b, &msg) != nil || msg.Type != want {
		c.t.Fatalf("got datagram %q, want type %q", b, want)
	}
	return b
}

func (c client) expectNothing() {
	c.t.Helper()
	if b := c.recv(300 * time.Millisecond); b != nil {
		c.t.Fatalf("got unexpected datagram %s", b)
	}
}

func (c client) subscribe(tok string) {
	c.t.Helper()
	c.send(protocol.UDPControl{Type: protocol.TypeSubscribe, Token: tok})
	c.expectType(protocol.TypeSubscribed)
}

var release = protocol.NewChapter{MangaID: "one-piece", Title: "One Piece", Chapter: 1101}

func TestTwoSubscribersReceiveAndUnsubscribedDoesNot(t *testing.T) {
	s, addr := startServer(t, 0)
	a, b, c := dial(t, addr), dial(t, addr), dial(t, addr)
	a.subscribe(token(t, 1))
	b.subscribe(token(t, 2))
	// c has a socket but never subscribed.

	sent, err := s.Broadcast(release)
	if err != nil || sent != 2 {
		t.Fatalf("Broadcast = %d, %v; want 2 sends", sent, err)
	}
	for name, cl := range map[string]client{"A": a, "B": b} {
		raw := cl.expectType(protocol.TypeNewChapter)
		var ev protocol.NewChapter
		if err := json.Unmarshal(raw, &ev); err != nil || ev != (protocol.NewChapter{Type: protocol.TypeNewChapter, MangaID: "one-piece", Title: "One Piece", Chapter: 1101}) {
			t.Errorf("%s got %s", name, raw)
		}
		if len(raw) >= protocol.MaxDatagram {
			t.Errorf("%s: datagram is %d bytes, want < %d", name, len(raw), protocol.MaxDatagram)
		}
	}
	c.expectNothing()
}

func TestUnsubscribeStopsAlerts(t *testing.T) {
	s, addr := startServer(t, 0)
	a := dial(t, addr)
	a.subscribe(token(t, 1))
	a.send(protocol.UDPControl{Type: protocol.TypeUnsubscribe})
	a.expectType(protocol.TypeUnsubscribed)

	if sent, err := s.Broadcast(release); err != nil || sent != 0 {
		t.Fatalf("Broadcast = %d, %v; want 0 sends", sent, err)
	}
	a.expectNothing()
}

func TestSubscribeNeedsValidToken(t *testing.T) {
	s, addr := startServer(t, 0)
	other := auth.NewTokens("another-secret-0123456789", time.Hour, anyUser)
	forged, err := other.Issue(1, "mallory")
	if err != nil {
		t.Fatal(err)
	}
	a := dial(t, addr)
	for _, tok := range []string{"", "not-a-jwt", forged} {
		a.send(protocol.UDPControl{Type: protocol.TypeSubscribe, Token: tok})
		a.expectType(protocol.TypeError)
	}
	if sent, _ := s.Broadcast(release); sent != 0 {
		t.Fatalf("Broadcast sent %d datagrams, want 0: rejected clients must not be subscribed", sent)
	}
	a.expectNothing()
}

func TestBadDatagramsAreIgnored(t *testing.T) {
	_, addr := startServer(t, 0)
	a := dial(t, addr)
	for _, raw := range []string{"not json", `{"type":"new_chapter","manga_id":"x"}`, `{"type":"subscribe"` /* cut off */} {
		if _, err := a.conn.Write([]byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	a.expectNothing()
	a.subscribe(token(t, 1)) // the listener still serves
}

// A receiver that closed its socket must not crash the server or stop
// delivery to the others.
func TestDeadReceiverDoesNotStopOthers(t *testing.T) {
	s, addr := startServer(t, 0)
	alive, dead := dial(t, addr), dial(t, addr)
	alive.subscribe(token(t, 1))
	dead.subscribe(token(t, 2))
	dead.conn.Close()

	for i := 0; i < 3; i++ {
		if _, err := s.Broadcast(release); err != nil {
			t.Fatalf("Broadcast: %v", err)
		}
		alive.expectType(protocol.TypeNewChapter)
	}
	alive.subscribe(token(t, 1)) // still reading datagrams after ICMP errors
}

func TestSubscriptionExpiresWithoutRefresh(t *testing.T) {
	s, addr := startServer(t, 100*time.Millisecond)
	a := dial(t, addr)
	a.subscribe(token(t, 1))
	time.Sleep(200 * time.Millisecond)
	if sent, _ := s.Broadcast(release); sent != 0 {
		t.Fatalf("Broadcast sent %d after the TTL, want 0", sent)
	}
	a.expectNothing()
	a.subscribe(token(t, 1))
	if sent, _ := s.Broadcast(release); sent != 1 {
		t.Fatalf("Broadcast sent %d after re-subscribe, want 1", sent)
	}
}

func TestOversizedNewChapterIsNotSent(t *testing.T) {
	s, addr := startServer(t, 0)
	a := dial(t, addr)
	a.subscribe(token(t, 1))
	big := release
	big.Title = strings.Repeat("x", protocol.MaxDatagram)
	if sent, err := s.Broadcast(big); err == nil || sent != 0 {
		t.Fatalf("Broadcast = %d, %v; want an error and 0 sends", sent, err)
	}
	a.expectNothing()
}

// Subscribes, unsubscribes and broadcasts from many goroutines; run with -race.
func TestConcurrentSubscribersAndBroadcasts(t *testing.T) {
	s, addr := startServer(t, 0)
	var wg sync.WaitGroup
	for i := int64(1); i <= 5; i++ {
		cl := dial(t, addr)
		tok := token(t, i)
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				typ := protocol.TypeSubscribe
				if j%2 == 1 {
					typ = protocol.TypeUnsubscribe
				}
				b, _ := json.Marshal(protocol.UDPControl{Type: typ, Token: tok})
				cl.conn.Write(b)
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if _, err := s.Broadcast(release); err != nil {
					t.Errorf("Broadcast: %v", err)
				}
			}
		}()
	}
	wg.Wait()
}

// anyUser is the user lookup for tests that do not exercise the deleted-user check.
func anyUser(context.Context, int64) (bool, error) { return true, nil }

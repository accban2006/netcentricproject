package tcphub

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"mangahub/internal/model/protocol"
)

// tempErr looks like a transient accept failure (e.g. too many open files).
type tempErr struct{}

func (tempErr) Error() string   { return "accept: too many open files" }
func (tempErr) Timeout() bool   { return false }
func (tempErr) Temporary() bool { return true }

// flakyListener fails the first Accept with a transient error, then delegates.
type flakyListener struct {
	net.Listener
	failed bool
}

func (l *flakyListener) Accept() (net.Conn, error) {
	if !l.failed {
		l.failed = true
		return nil, tempErr{}
	}
	return l.Listener.Accept()
}

func TestReviewServeSurvivesTransientAcceptError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	done := make(chan error, 1)
	go func() { done <- New(testTokens, time.Second).Serve(&flakyListener{Listener: ln}) }()

	select {
	case err := <-done:
		var ne net.Error
		t.Fatalf("Serve stopped on a transient accept error (temporary=%v): %v",
			errors.As(err, &ne), err)
	case <-time.After(300 * time.Millisecond):
	}
}

// alwaysFailingListener returns a transient error until it is closed.
type alwaysFailingListener struct {
	net.Listener
	closed chan struct{}
}

func (l *alwaysFailingListener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	default:
		return nil, tempErr{}
	}
}

func (l *alwaysFailingListener) Close() error {
	close(l.closed)
	return l.Listener.Close()
}

// Closing the listener while Serve sleeps at maximum backoff must still stop
// it within about one backoff period, so backend shutdown stays bounded.
func TestReviewShutdownDuringBackoffIsBounded(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fl := &alwaysFailingListener{Listener: ln, closed: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- New(testTokens, time.Second).Serve(fl) }()

	time.Sleep(2 * time.Second) // backoff has reached its 1s cap by now
	start := time.Now()
	fl.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v, want nil", err)
		}
		if d := time.Since(start); d > 1200*time.Millisecond {
			t.Fatalf("Serve took %v to stop after close, want <= 1.2s", d)
		} else {
			t.Logf("Serve stopped %v after close", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not stop after listener close")
	}
}

// --- F03 review (Agent 3) ---

func authLine(t *testing.T, userID int64) []byte {
	t.Helper()
	line, err := json.Marshal(protocol.TCPAuth{Type: protocol.TypeAuth, Token: token(t, userID)})
	if err != nil {
		t.Fatal(err)
	}
	return append(line, '\n')
}

// TCP is a byte stream: one auth line delivered in several writes is still one message.
func TestReviewAuthSplitAcrossWrites(t *testing.T) {
	h, ln := startHub(t, 2*time.Second)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	line := authLine(t, 7)
	for _, part := range [][]byte{line[:5], line[5 : len(line)/2], line[len(line)/2:]} {
		if _, err := conn.Write(part); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	c := &client{conn: conn, r: bufio.NewReader(conn)}
	var ack protocol.TCPAuthResult
	c.read(t, &ack)
	if ack.Type != protocol.TypeAuthOK || ack.SessionID == "" {
		t.Fatalf("ack after split auth = %+v", ack)
	}
	waitSessions(t, h, 7, 1)
}

// Auth plus extra lines (and a partial line) in a single write: the auth is
// processed, the extra input does not kill the session, events still arrive.
func TestReviewAuthAndExtraLinesInOneWrite(t *testing.T) {
	h, ln := startHub(t, time.Second)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	payload := append(authLine(t, 8), []byte("{\"type\":\"noise\"}\nnot json\n{\"partial\":")...)
	if _, err := conn.Write(payload); err != nil {
		t.Fatal(err)
	}
	c := &client{conn: conn, r: bufio.NewReader(conn)}
	var ack protocol.TCPAuthResult
	c.read(t, &ack)
	if ack.Type != protocol.TypeAuthOK {
		t.Fatalf("ack = %+v", ack)
	}
	waitSessions(t, h, 8, 1)
	if n := h.Publish(8, "", protocol.ProgressUpdated{MangaID: "bleach", Chapter: 4, Version: 3}); n != 1 {
		t.Fatalf("Publish queued for %d sessions, want 1", n)
	}
	var ev protocol.ProgressUpdated
	c.read(t, &ev)
	if ev.MangaID != "bleach" || ev.Version != 3 || ev.Type != protocol.TypeProgressUpdated {
		t.Fatalf("event = %+v", ev)
	}
}

// A line longer than the limit before auth is dropped at once (not after the
// auth timeout) and never answered.
func TestReviewOverlongLineBeforeAuthIsClosed(t *testing.T) {
	h, ln := startHub(t, 5*time.Second)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	if _, err := conn.Write([]byte(strings.Repeat("x", protocol.MaxTCPLine+100))); err != nil {
		t.Fatal(err)
	}
	// Unread input makes the close an RST on Windows, so a reset also counts as closed; a timeout does not.
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(conn)
	if errors.Is(err, os.ErrDeadlineExceeded) || len(got) != 0 {
		t.Fatalf("got %q, err %v; want the server to close without a reply", got, err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("overlong line closed after %v, want well before the 5s auth timeout", d)
	}
	if n := h.SessionCount(0); n != 0 {
		t.Fatalf("sessions registered: %d", n)
	}
}

// After auth, an overlong line ends only that session; the other session of
// the same user keeps receiving events.
func TestReviewOverlongLineAfterAuthEndsOnlyThatSession(t *testing.T) {
	h, ln := startHub(t, time.Second)
	bad := connect(t, ln.Addr().String(), 9)
	good := connect(t, ln.Addr().String(), 9)
	waitSessions(t, h, 9, 2)
	if _, err := bad.conn.Write([]byte(strings.Repeat("y", protocol.MaxTCPLine+10))); err != nil {
		t.Fatal(err)
	}
	waitSessions(t, h, 9, 1)
	h.Publish(9, "", protocol.ProgressUpdated{MangaID: "naruto", Chapter: 1, Version: 2})
	var ev protocol.ProgressUpdated
	good.read(t, &ev)
	if ev.MangaID != "naruto" {
		t.Fatalf("good session got %+v", ev)
	}
}

// A client that sends half an auth line and disconnects leaves no session and
// the hub keeps accepting.
func TestReviewClientClosesMidAuth(t *testing.T) {
	h, ln := startHub(t, 2*time.Second)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	line := authLine(t, 10)
	if _, err := conn.Write(line[:len(line)/2]); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	time.Sleep(100 * time.Millisecond)
	if n := h.SessionCount(10); n != 0 {
		t.Fatalf("half-authenticated client registered %d sessions", n)
	}
	connect(t, ln.Addr().String(), 10)
	waitSessions(t, h, 10, 1)
}

// Several users with several sessions each, publishing concurrently (run with
// -race): every session receives exactly its own user's events, except the
// events its own session ID excluded.
func TestReviewConcurrentPublishManyUsersAndSessions(t *testing.T) {
	const users, perUser, events = 3, 4, 10
	h, ln := startHub(t, time.Second)
	clients := map[int64][]*client{}
	for u := int64(1); u <= users; u++ {
		for range perUser {
			clients[u] = append(clients[u], connect(t, ln.Addr().String(), 100+u))
		}
		waitSessions(t, h, 100+u, perUser)
	}
	var wg sync.WaitGroup
	for u := int64(1); u <= users; u++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sender := clients[u][0].id
			for i := range events {
				if n := h.Publish(100+u, sender, protocol.ProgressUpdated{MangaID: fmt.Sprintf("user-%d", u), Chapter: i, Version: i + 2}); n != perUser-1 {
					t.Errorf("user %d publish %d queued for %d sessions, want %d", u, i, n, perUser-1)
				}
			}
		}()
	}
	wg.Wait()
	for u, cs := range clients {
		cs[0].expectNothing(t, 100*time.Millisecond)
		for _, c := range cs[1:] {
			seen := map[int]bool{}
			for range events {
				var ev protocol.ProgressUpdated
				c.read(t, &ev)
				if ev.MangaID != fmt.Sprintf("user-%d", u) {
					t.Fatalf("session of user %d got another user's event %+v", u, ev)
				}
				seen[ev.Version] = true
			}
			if len(seen) != events {
				t.Fatalf("session of user %d got %d distinct versions, want %d", u, len(seen), events)
			}
			c.expectNothing(t, 50*time.Millisecond)
		}
	}
}

// --- s3-network-contract review (Agent 3) ---

// N02: the auth deadline is absolute. A client that keeps dribbling bytes of an
// auth line without ever sending '\n' is still closed at authTimeout.
func TestReviewDribbledAuthHitsAbsoluteDeadline(t *testing.T) {
	h, ln := startHub(t, 300*time.Millisecond)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	line := authLine(t, 11)
	line = line[:len(line)-1] // no newline: never a complete message
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		for _, b := range line {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if _, err := conn.Write([]byte{b}); err != nil {
				return // server closed
			}
		}
	}()
	start := time.Now()
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	got, err := io.ReadAll(conn)
	if errors.Is(err, os.ErrDeadlineExceeded) || len(got) != 0 {
		t.Fatalf("got %q, err %v; want a close without reply", got, err)
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("dribbling client closed after %v, want about the 300ms auth timeout", d)
	}
	if n := h.SessionCount(11); n != 0 {
		t.Fatalf("user 11 has %d sessions, want 0", n)
	}
}

// N03: the auth ack and the rejection are written with the write deadline
// too. A peer that sends its first line and never reads must not pin the
// handler: after the deadline the server gives up and closes, so a late read
// sees EOF instead of the reply.
func TestReviewAckAndRejectWritesAreBounded(t *testing.T) {
	for name, line := range map[string][]byte{
		"auth ack":  authLine(t, 12),
		"rejection": []byte(`{"type":"auth","token":"bad"}` + "\n"),
	} {
		t.Run(name, func(t *testing.T) {
			h := New(testTokens, time.Second)
			h.writeTimeout = 200 * time.Millisecond
			ln := newPipeListener()
			go h.Serve(ln)
			defer ln.Close()

			conn := ln.dial()
			defer conn.Close()
			if _, err := conn.Write(line); err != nil {
				t.Fatal(err)
			}
			time.Sleep(600 * time.Millisecond) // well past the 200ms write deadline
			conn.SetReadDeadline(time.Now().Add(time.Second))
			got, err := io.ReadAll(conn)
			if errors.Is(err, os.ErrDeadlineExceeded) || len(got) != 0 {
				t.Fatalf("late read got %q, err %v; want EOF (server gave up the write and closed)", got, err)
			}
			if n := h.SessionCount(12); n != 0 {
				t.Fatalf("user 12 has %d sessions, want 0", n)
			}
		})
	}
}

// N03 under -race: sessions connect and disconnect while other goroutines
// publish and count. Every session is unregistered in the end and the hub
// still serves a new session.
func TestReviewChurnWhilePublishing(t *testing.T) {
	h, ln := startHub(t, time.Second)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				h.Publish(13, "", protocol.ProgressUpdated{MangaID: "one-piece", Chapter: i % 100, Version: i})
				h.SessionCount(13)
			}
		}()
	}
	for range 30 {
		c := connect(t, ln.Addr().String(), 13)
		c.conn.Close()
	}
	close(stop)
	wg.Wait()
	waitSessions(t, h, 13, 0)

	c := connect(t, ln.Addr().String(), 13)
	waitSessions(t, h, 13, 1)
	h.Publish(13, "", protocol.ProgressUpdated{MangaID: "after-churn", Chapter: 1, Version: 1})
	for {
		var ev protocol.ProgressUpdated
		c.read(t, &ev)
		if ev.MangaID == "after-churn" {
			return
		}
	}
}

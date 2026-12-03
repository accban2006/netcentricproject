package tcphub

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"mangahub/internal/controller/auth"
	"mangahub/internal/model/protocol"
)

var testTokens = auth.NewTokens("tcphub-test-secret-0123456789", time.Hour, anyUser)

func token(t *testing.T, userID int64) string {
	t.Helper()
	tok, err := testTokens.Issue(userID, "user")
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// startHub serves a Hub on a loopback port; the listener closes at cleanup.
func startHub(t *testing.T, authTimeout time.Duration) (*Hub, net.Listener) {
	t.Helper()
	h := New(testTokens, authTimeout)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go h.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return h, ln
}

type client struct {
	conn net.Conn
	r    *bufio.Reader
	id   string
}

// connect authenticates as userID and returns the session from the ack.
func connect(t *testing.T, addr string, userID int64) *client {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	line, _ := json.Marshal(protocol.TCPAuth{Type: protocol.TypeAuth, Token: token(t, userID)})
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	c := &client{conn: conn, r: bufio.NewReader(conn)}
	var ack protocol.TCPAuthResult
	c.read(t, &ack)
	if ack.Type != protocol.TypeAuthOK || ack.SessionID == "" {
		t.Fatalf("auth ack = %+v, want auth_ok with session_id", ack)
	}
	c.id = ack.SessionID
	return c
}

func (c *client) read(t *testing.T, v any) {
	t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := c.r.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read line: %v", err)
	}
	if err := json.Unmarshal(line, v); err != nil {
		t.Fatalf("decode %q: %v", line, err)
	}
}

// expectNothing asserts no bytes arrive within d (a read timeout, not data or EOF).
func (c *client) expectNothing(t *testing.T, d time.Duration) {
	t.Helper()
	c.conn.SetReadDeadline(time.Now().Add(d))
	line, err := c.r.ReadBytes('\n')
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("got %q, err %v; want nothing within %v", line, err, d)
	}
}

// expectClosed asserts the server closes the connection; it returns what was
// sent before the close.
func expectClosed(t *testing.T, conn net.Conn, within time.Duration) []byte {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(within))
	got, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("read: %v (got %q); want the server to close within %v", err, got, within)
	}
	return got
}

func waitSessions(t *testing.T, h *Hub, userID int64, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for h.SessionCount(userID) != want {
		if time.Now().After(deadline) {
			t.Fatalf("user %d has %d sessions, want %d", userID, h.SessionCount(userID), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// F03: A1 changes progress; A2 (same user) gets the event, A1 does not get
// its own event back, and C (another user) gets nothing.
func TestPublishGoesOnlyToOtherSessionsOfSameUser(t *testing.T) {
	h, ln := startHub(t, time.Second)
	a1 := connect(t, ln.Addr().String(), 1)
	a2 := connect(t, ln.Addr().String(), 1)
	c := connect(t, ln.Addr().String(), 2)
	if a1.id == a2.id {
		t.Fatalf("two sessions share ID %q", a1.id)
	}

	n := h.Publish(1, a1.id, protocol.ProgressUpdated{MangaID: "one-piece", Chapter: 25, Status: "reading", Version: 2})
	if n != 1 {
		t.Fatalf("Publish queued for %d sessions, want 1 (only A2)", n)
	}
	var ev protocol.ProgressUpdated
	a2.read(t, &ev)
	want := protocol.ProgressUpdated{Type: "progress_updated", MangaID: "one-piece", Chapter: 25, Status: "reading", Version: 2}
	if ev != want {
		t.Fatalf("A2 got %+v, want %+v", ev, want)
	}
	a1.expectNothing(t, 200*time.Millisecond)
	c.expectNothing(t, 200*time.Millisecond)
}

func TestConnWithoutAuthIsClosedAfterTimeout(t *testing.T) {
	h, ln := startHub(t, 200*time.Millisecond)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	start := time.Now()
	if got := expectClosed(t, conn, 2*time.Second); len(got) != 0 {
		t.Fatalf("server sent %q to a silent client, want a plain close", got)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("closed after %v, want about the 200ms auth timeout", d)
	}
	if n := h.SessionCount(0); n != 0 {
		t.Fatalf("session registered without auth: %d", n)
	}
}

func TestBadFirstMessageIsRejected(t *testing.T) {
	_, ln := startHub(t, time.Second)
	for name, line := range map[string]string{
		"invalid token": `{"type":"auth","token":"not-a-jwt"}` + "\n",
		"not auth":      `{"type":"progress_updated","manga_id":"x"}` + "\n",
		"not JSON":      "hello\n",
	} {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
		var res protocol.TCPAuthResult
		got := expectClosed(t, conn, 2*time.Second)
		if err := json.Unmarshal(got, &res); err != nil || res.Type != protocol.TypeError || res.Error == "" {
			t.Errorf("%s: server sent %q, want one error line and close", name, got)
		}
		conn.Close()
	}
}

// TCP is a byte stream: a valid auth object without the '\n' frame
// delimiter is not a message, so the session is never authenticated.
func TestAuthWithoutNewlineIsNotProcessed(t *testing.T) {
	h, ln := startHub(t, 300*time.Millisecond)
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	line, _ := json.Marshal(protocol.TCPAuth{Type: protocol.TypeAuth, Token: token(t, 1)})
	if _, err := conn.Write(line); err != nil {
		t.Fatal(err)
	}
	if got := expectClosed(t, conn, 2*time.Second); len(got) != 0 {
		t.Fatalf("server answered %q to an unterminated line, want no reply", got)
	}
	if n := h.SessionCount(1); n != 0 {
		t.Fatalf("user 1 has %d sessions, want 0", n)
	}
}

func TestDisconnectRemovesSession(t *testing.T) {
	h, ln := startHub(t, time.Second)
	a1 := connect(t, ln.Addr().String(), 1)
	a2 := connect(t, ln.Addr().String(), 1)
	waitSessions(t, h, 1, 2)
	a2.conn.Close()
	waitSessions(t, h, 1, 1)
	if n := h.Publish(1, "", protocol.ProgressUpdated{MangaID: "naruto", Chapter: 3, Version: 2}); n != 1 {
		t.Fatalf("Publish after disconnect queued for %d sessions, want 1", n)
	}
	var ev protocol.ProgressUpdated
	a1.read(t, &ev)
	if ev.MangaID != "naruto" {
		t.Fatalf("remaining session got %+v", ev)
	}
}

// A client that never reads must not block Publish (it runs inside the HTTP
// handler); the hub drops it once its queue is full.
func TestStuckClientDoesNotBlockPublish(t *testing.T) {
	h, ln := startHub(t, time.Second)
	connect(t, ln.Addr().String(), 1) // never reads again
	start := time.Now()
	for i := range 100000 {
		h.Publish(1, "", protocol.ProgressUpdated{MangaID: "one-piece", Chapter: i % 1000, Version: i})
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("100000 publishes to a stuck client took %v", d)
	}
	waitSessions(t, h, 1, 0)
}

func TestServeStopsAndClosesSessionsWithListener(t *testing.T) {
	h := New(testTokens, time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- h.Serve(ln) }()
	c := connect(t, ln.Addr().String(), 1)

	ln.Close()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v, want nil after listener close", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return after listener close")
	}
	expectClosed(t, c.conn, 2*time.Second)
}

// pipeListener hands out in-memory net.Pipe conns. A Pipe write blocks until
// the peer reads, so a client that stops reading really stalls the server's Write.
type pipeListener struct {
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{conns: make(chan net.Conn), done: make(chan struct{})}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func (l *pipeListener) dial() net.Conn {
	srv, cli := net.Pipe()
	l.conns <- srv
	return cli
}

// N03: a session whose peer stops reading is dropped when the write deadline
// expires, even when its queue never fills (so Publish's queue-full path is not involved).
func TestStalledWriteHitsDeadlineAndUnregisters(t *testing.T) {
	h := New(testTokens, time.Second)
	h.writeTimeout = 200 * time.Millisecond
	ln := newPipeListener()
	go h.Serve(ln)
	t.Cleanup(func() { ln.Close() })

	conn := ln.dial()
	defer conn.Close()
	line, _ := json.Marshal(protocol.TCPAuth{Type: protocol.TypeAuth, Token: token(t, 1)})
	if _, err := conn.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	c := &client{conn: conn, r: bufio.NewReader(conn)}
	var ack protocol.TCPAuthResult
	c.read(t, &ack)
	if ack.Type != protocol.TypeAuthOK {
		t.Fatalf("ack = %+v", ack)
	}
	waitSessions(t, h, 1, 1)

	start := time.Now()
	if n := h.Publish(1, "", protocol.ProgressUpdated{MangaID: "one-piece", Chapter: 1, Version: 1}); n != 1 {
		t.Fatalf("Publish queued for %d sessions, want 1", n)
	}
	waitSessions(t, h, 1, 0) // the client never reads the event
	if d := time.Since(start); d < 150*time.Millisecond {
		t.Fatalf("session dropped after %v, before the 200ms write deadline", d)
	}
	// The server closed its end: the client sees EOF, not a hang.
	conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := c.r.ReadByte(); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("client read after drop: %v, want EOF", err)
	}
}

// N02: tokens that parse as JWTs but must not authenticate.
func TestExpiredOrForeignTokenIsRejected(t *testing.T) {
	h, ln := startHub(t, time.Second)
	expired, err := auth.NewTokens("tcphub-test-secret-0123456789", -time.Minute, anyUser).Issue(1, "user")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := auth.NewTokens("some-other-secret-0123456789", time.Hour, anyUser).Issue(1, "user")
	if err != nil {
		t.Fatal(err)
	}
	for name, tok := range map[string]string{"expired": expired, "other secret": foreign, "empty": ""} {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		line, _ := json.Marshal(protocol.TCPAuth{Type: protocol.TypeAuth, Token: tok})
		if _, err := conn.Write(append(line, '\n')); err != nil {
			t.Fatal(err)
		}
		var res protocol.TCPAuthResult
		got := expectClosed(t, conn, 2*time.Second)
		if err := json.Unmarshal(got, &res); err != nil || res.Type != protocol.TypeError {
			t.Errorf("%s token: server sent %q, want one error line and close", name, got)
		}
		conn.Close()
	}
	if n := h.SessionCount(1); n != 0 {
		t.Fatalf("user 1 has %d sessions after bad tokens, want 0", n)
	}
}

// anyUser is the user lookup for tests that do not exercise the deleted-user check.
func anyUser(context.Context, int64) (bool, error) { return true, nil }

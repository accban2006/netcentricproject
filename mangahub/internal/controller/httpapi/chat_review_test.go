package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"mangahub/internal/model/protocol"
)

// The token is accepted only in the Authorization header with the Bearer
// scheme; other placements are 401 JSON and never upgraded.
func TestReviewWSTokenOnlyInBearerHeader(t *testing.T) {
	srv := newTestBackend(t, "127.0.0.1:1")
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	cases := map[string]struct {
		url string
		hdr http.Header
	}{
		"query token":     {wsURL(srv.URL) + "?token=" + url.QueryEscape(tok), nil},
		"no scheme":       {wsURL(srv.URL), http.Header{"Authorization": {tok}}},
		"lowercase":       {wsURL(srv.URL), http.Header{"Authorization": {"bearer " + tok}}},
		"cookie":          {wsURL(srv.URL), http.Header{"Cookie": {"token=" + tok}}},
		"bearer no token": {wsURL(srv.URL), http.Header{"Authorization": {"Bearer "}}},
	}
	for name, c := range cases {
		conn, resp, err := websocket.DefaultDialer.Dial(c.url, c.hdr)
		if conn != nil {
			conn.Close()
			t.Fatalf("%s: upgraded", name)
		}
		if !errors.Is(err, websocket.ErrBadHandshake) || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: err=%v resp=%v, want 401", name, err, resp)
		}
		var body map[string]string
		if json.NewDecoder(resp.Body).Decode(&body) != nil || body["error"] == "" {
			t.Fatalf("%s: body is not a JSON error", name)
		}
		resp.Body.Close()
	}
}

// Gorilla's default origin check refuses a cross-origin handshake (a web page
// using a stolen token cannot open the socket); the refusal is JSON too.
func TestReviewWSForeignOriginRefused(t *testing.T) {
	srv := newTestBackend(t, "127.0.0.1:1")
	register(t, srv.URL, "alice", "secret123")
	tok := login(t, srv.URL, "alice", "secret123")
	hdr := http.Header{"Authorization": {"Bearer " + tok}, "Origin": {"http://evil.example"}}
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL(srv.URL), hdr)
	if conn != nil {
		conn.Close()
		t.Fatal("cross-origin handshake upgraded")
	}
	if !errors.Is(err, websocket.ErrBadHandshake) || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("err=%v resp=%v, want 403", err, resp)
	}
	var body map[string]string
	if json.NewDecoder(resp.Body).Decode(&body) != nil || body["error"] == "" {
		t.Fatal("403 body is not a JSON error")
	}
	resp.Body.Close()

	hdr.Set("Origin", srv.URL) // same origin is fine
	conn, _, err = websocket.DefaultDialer.Dial(wsURL(srv.URL), hdr)
	if err != nil {
		t.Fatalf("same-origin handshake: %v", err)
	}
	conn.Close()
}

// Two sessions of one user are two clients: both get the room's messages,
// and closing one leaves the other in the room.
func TestReviewWSTwoSessionsOfOneUser(t *testing.T) {
	srv := newTestBackend(t, "127.0.0.1:1")
	register(t, srv.URL, "alice", "secret123")
	register(t, srv.URL, "bob", "secret123")
	var conns []*websocket.Conn
	for _, u := range []string{"alice", "alice", "bob"} {
		conn, _, err := dialWS(srv.URL, login(t, srv.URL, u, "secret123"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		if err := conn.WriteJSON(protocol.ChatMessage{Type: protocol.TypeJoin, Room: "general"}); err != nil {
			t.Fatal(err)
		}
		var m protocol.ChatMessage
		if err := conn.ReadJSON(&m); err != nil || m.Type != protocol.TypeJoined {
			t.Fatalf("join: %+v %v", m, err)
		}
		conns = append(conns, conn)
	}
	expect := func(c *websocket.Conn, text string) {
		t.Helper()
		var m protocol.ChatMessage
		if err := c.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := c.ReadJSON(&m); err != nil || m.Text != text {
			t.Fatalf("got %+v %v, want %q", m, err, text)
		}
	}
	if err := conns[2].WriteJSON(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "to both"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range conns {
		expect(c, "to both")
	}
	conns[0].Close()
	if err := conns[2].WriteJSON(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "after close"}); err != nil {
		t.Fatal(err)
	}
	expect(conns[1], "after close")
	expect(conns[2], "after close")
}

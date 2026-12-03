package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"mangahub/internal/controller/auth"
	"mangahub/internal/model/protocol"
)

func wsURL(base string) string { return "ws" + strings.TrimPrefix(base, "http") + "/ws" }

func dialWS(base, token string) (*websocket.Conn, *http.Response, error) {
	hdr := http.Header{}
	if token != "" {
		hdr.Set("Authorization", "Bearer "+token)
	}
	return websocket.DefaultDialer.Dial(wsURL(base), hdr)
}

// The JWT is verified before the upgrade: without a valid one the server
// answers 401 JSON and no WebSocket is opened.
func TestWSUpgradeNeedsValidJWT(t *testing.T) {
	srv := newTestBackend(t, "127.0.0.1:1")
	expired, err := auth.NewTokens(testSecret, time.Nanosecond, anyUser).Issue(1, "alice")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Millisecond)
	wrongKey, err := auth.NewTokens("another-secret-0123456789", time.Hour, anyUser).Issue(1, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for name, token := range map[string]string{"none": "", "garbage": "abc", "expired": expired, "wrong key": wrongKey} {
		conn, resp, err := dialWS(srv.URL, token)
		if conn != nil {
			conn.Close()
			t.Fatalf("%s: upgraded", name)
		}
		if !errors.Is(err, websocket.ErrBadHandshake) || resp == nil || resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s: err=%v resp=%v, want 401 bad handshake", name, err, resp)
		}
		var body map[string]string
		if json.NewDecoder(resp.Body).Decode(&body) != nil || body["error"] == "" {
			t.Fatalf("%s: body is not JSON error: %v", name, body)
		}
		resp.Body.Close()
	}

	// A valid token on a plain GET (not a WebSocket handshake) is a JSON 400.
	register(t, srv.URL, "alice", "secret123")
	code, body := do(t, http.MethodGet, srv.URL+"/ws", login(t, srv.URL, "alice", "secret123"), "")
	if code != http.StatusBadRequest || body["error"] == nil {
		t.Fatalf("plain GET /ws = %d %v, want 400 JSON", code, body)
	}
}

// Through the real router, chat carries the username from the JWT and stays
// inside the room.
func TestWSChatThroughRouter(t *testing.T) {
	srv := newTestBackend(t, "127.0.0.1:1")
	conns := map[string]*websocket.Conn{}
	for _, u := range []string{"alice", "bob", "charlie"} {
		register(t, srv.URL, u, "secret123")
		conn, _, err := dialWS(srv.URL, login(t, srv.URL, u, "secret123"))
		if err != nil {
			t.Fatalf("%s: %v", u, err)
		}
		t.Cleanup(func() { conn.Close() })
		conns[u] = conn
	}
	read := func(u string, wait time.Duration) (protocol.ChatMessage, error) {
		var m protocol.ChatMessage
		if err := conns[u].SetReadDeadline(time.Now().Add(wait)); err != nil {
			return m, err
		}
		return m, conns[u].ReadJSON(&m)
	}
	for u, room := range map[string]string{"alice": "general", "bob": "general", "charlie": "spoilers"} {
		if err := conns[u].WriteJSON(protocol.ChatMessage{Type: protocol.TypeJoin, Room: room}); err != nil {
			t.Fatal(err)
		}
		if m, err := read(u, 2*time.Second); err != nil || m.Type != protocol.TypeJoined || m.Room != room {
			t.Fatalf("%s join: %+v %v", u, m, err)
		}
	}
	if err := conns["bob"].WriteJSON(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "hello", From: "alice"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"alice", "bob"} {
		m, err := read(u, 2*time.Second)
		if err != nil || m.Type != protocol.TypeChat || m.From != "bob" || m.Text != "hello" || m.Room != "general" {
			t.Fatalf("%s got %+v %v, want chat from bob", u, m, err)
		}
	}
	if m, err := read("charlie", 300*time.Millisecond); err == nil {
		t.Fatalf("charlie in another room got %+v", m)
	}
}

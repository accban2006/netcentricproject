package wshub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"mangahub/internal/model/chatlog"
	"mangahub/internal/model/protocol"
)

// startHub serves h on a loopback port. The test handler takes the identity
// from the query string; the real router takes it from a verified JWT.
func startHub(t *testing.T, h *Hub) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
		h.ServeWS(w, r, id, r.URL.Query().Get("name"))
	}))
	t.Cleanup(func() {
		h.Close()
		srv.Close()
	})
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

type peer struct {
	t    *testing.T
	conn *websocket.Conn
}

func dial(t *testing.T, url string, id int64, name string) *peer {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("%s?id=%d&name=%s", url, id, name), nil)
	if err != nil {
		t.Fatalf("dial %s: %v", name, err)
	}
	t.Cleanup(func() { conn.Close() })
	return &peer{t, conn}
}

func (p *peer) send(m protocol.ChatMessage) {
	p.t.Helper()
	if err := p.conn.WriteJSON(m); err != nil {
		p.t.Fatalf("write: %v", err)
	}
}

func (p *peer) next(wait time.Duration) (protocol.ChatMessage, error) {
	var m protocol.ChatMessage
	if err := p.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		return m, err
	}
	err := p.conn.ReadJSON(&m)
	return m, err
}

func (p *peer) expect(typ string) protocol.ChatMessage {
	p.t.Helper()
	m, err := p.next(2 * time.Second)
	if err != nil {
		p.t.Fatalf("waiting for %s: %v", typ, err)
	}
	if m.Type != typ {
		p.t.Fatalf("got %+v, want type %s", m, typ)
	}
	return m
}

// expectNothing fails if a message arrives within d. The read deadline that
// ends it breaks the connection, so call it last for a peer.
func (p *peer) expectNothing(d time.Duration) {
	p.t.Helper()
	if m, err := p.next(d); err == nil {
		p.t.Fatalf("got unexpected %+v", m)
	}
}

func (p *peer) join(room string) {
	p.t.Helper()
	p.send(protocol.ChatMessage{Type: protocol.TypeJoin, Room: room})
	p.expect(protocol.TypeJoined)
}

func members(h *Hub, room string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.rooms[room])
}

func clients(h *Hub) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

func waitFor(t *testing.T, what string, within time.Duration, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", within, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Alice and Bob share general, Charlie is in another room: only general
// members get the message, the sender included, with From from the identity
// and not from the client's own "from" field.
func TestChatReachesOnlyRoomMembers(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	alice, bob, charlie := dial(t, url, 1, "alice"), dial(t, url, 2, "bob"), dial(t, url, 3, "charlie")
	alice.join("general")
	bob.join("general")
	charlie.join("one-piece")

	alice.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "hi bob", From: "mallory"})
	for _, p := range []*peer{alice, bob} {
		got := p.expect(protocol.TypeChat)
		if got.Room != "general" || got.Text != "hi bob" || got.From != "alice" {
			t.Fatalf("got %+v, want general/hi bob from alice", got)
		}
	}
	charlie.expectNothing(300 * time.Millisecond)
}

// The room field is not trusted: a client that did not join general cannot
// post to it, and leaving a room stops its messages.
func TestMembershipIsCheckedByServer(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	alice, charlie := dial(t, url, 1, "alice"), dial(t, url, 3, "charlie")
	alice.join("general")
	charlie.join("other")

	charlie.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "sneaky"})
	if e := charlie.expect(protocol.TypeError); !strings.Contains(e.Error, "join room general") {
		t.Fatalf("error = %q", e.Error)
	}
	charlie.send(protocol.ChatMessage{Type: protocol.TypeLeave, Room: "general"})
	charlie.expect(protocol.TypeError)

	charlie.join("general")
	charlie.send(protocol.ChatMessage{Type: protocol.TypeLeave, Room: "general"})
	charlie.expect(protocol.TypeLeft)
	alice.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "after leave"})
	alice.expect(protocol.TypeChat)
	charlie.expectNothing(300 * time.Millisecond)
	alice.expectNothing(100 * time.Millisecond) // the sneaky message never reached alice
}

// Chat is saved to chat.db: after a backend restart (new hub, reopened
// database) a client joining general gets its history, oldest first, with the
// original sender and time; a client joining another room gets none of it.
func TestHistoryReplayedOnJoinAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.db")
	open := func() *chatlog.Log {
		l, err := chatlog.Open(path)
		if err != nil {
			t.Fatalf("open chat db: %v", err)
		}
		return l
	}

	first := open()
	h := New(first)
	url := startHub(t, h)
	alice := dial(t, url, 1, "alice")
	alice.join("general")
	for _, text := range []string{"one", "two"} {
		alice.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: text})
		if got := alice.expect(protocol.TypeChat); got.At == "" {
			t.Fatalf("live message has no time: %+v", got)
		}
	}
	h.Close()
	if err := first.Close(); err != nil {
		t.Fatalf("close chat db: %v", err)
	}

	second := open()
	t.Cleanup(func() { second.Close() })
	url = startHub(t, New(second))
	bob, charlie := dial(t, url, 2, "bob"), dial(t, url, 3, "charlie")
	bob.join("general")
	for _, want := range []string{"one", "two"} {
		got := bob.expect(protocol.TypeChat)
		if got.Text != want || got.From != "alice" || got.Room != "general" || got.At == "" {
			t.Fatalf("history: got %+v, want %q from alice", got, want)
		}
	}
	charlie.join("spoilers")
	charlie.expectNothing(300 * time.Millisecond)
	bob.expectNothing(100 * time.Millisecond) // history is sent once, not repeated
}

func TestBadMessagesGetErrorAndKeepConnection(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	p := dial(t, url, 1, "alice")
	p.join("general")
	for _, raw := range []string{
		`not json`,
		`{"type":"join","room":""}`,
		`{"type":"join","room":"General"}`,
		`{"type":"join","room":"` + strings.Repeat("a", 33) + `"}`,
		`{"type":"chat","room":"general","text":""}`,
		`{"type":"chat","room":"general","text":"   "}`,
		`{"type":"chat","room":"general","text":"hi\n12:00:00 bob: fake line"}`,
		`{"type":"chat","room":"general","text":"\u001b[2Jcleared"}`,
		`{"type":"chat","room":"general","text":"` + strings.Repeat("x", protocol.MaxChatLen+1) + `"}`,
		`{"type":"shout","room":"general","text":"x"}`,
	} {
		if err := p.conn.WriteMessage(websocket.TextMessage, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if m := p.expect(protocol.TypeError); m.Error == "" {
			t.Fatalf("%s: empty error", raw)
		}
	}
	p.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: strings.Repeat("é", protocol.MaxChatLen)})
	p.expect(protocol.TypeChat)
}

// A frame above the read limit ends that connection only.
func TestOversizedFrameClosesOnlyThatClient(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	big, alice := dial(t, url, 1, "big"), dial(t, url, 2, "alice")
	alice.join("general")
	if err := big.conn.WriteMessage(websocket.TextMessage, []byte(strings.Repeat("x", maxFrame+1))); err != nil {
		t.Fatal(err)
	}
	if _, err := big.next(2 * time.Second); err == nil {
		t.Fatal("oversized frame: connection still open")
	}
	waitFor(t, "big client removed", 2*time.Second, func() bool { return clients(h) == 1 })
	alice.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "still here"})
	alice.expect(protocol.TypeChat)
}

// Bob disconnecting removes him from the room; the hub keeps serving Alice.
func TestDisconnectedClientIsRemoved(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	alice, bob := dial(t, url, 1, "alice"), dial(t, url, 2, "bob")
	alice.join("general")
	bob.join("general")
	if members(h, "general") != 2 {
		t.Fatalf("members = %d, want 2", members(h, "general"))
	}
	bob.conn.Close() // abrupt: no close frame
	waitFor(t, "bob removed from general", 2*time.Second, func() bool { return members(h, "general") == 1 && clients(h) == 1 })

	alice.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "anyone?"})
	alice.expect(protocol.TypeChat)
	carol := dial(t, url, 3, "carol")
	carol.join("general")
	alice.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "hi carol"})
	if got := carol.expect(protocol.TypeChat); got.Text != "hi carol" {
		t.Fatalf("carol got %+v", got)
	}
}

// A client whose TCP connection stays open but that never reads (so never
// answers ping with pong) is dropped after pongWait.
func TestUnresponsiveClientIsDroppedByPingPong(t *testing.T) {
	h := New(nil)
	h.pongWait = 300 * time.Millisecond
	url := startHub(t, h)
	alice := dial(t, url, 1, "alice")
	alice.join("general")
	silent := dial(t, url, 2, "silent")
	silent.join("general")
	// silent never reads again, so gorilla never answers the server's pings.

	time.Sleep(h.pongWait / 2)
	if clients(h) != 2 {
		t.Fatalf("clients = %d before pongWait, want 2", clients(h))
	}
	// alice keeps reading, so her client library answers pings.
	go func() {
		for {
			if _, _, err := alice.conn.NextReader(); err != nil {
				return
			}
		}
	}()
	waitFor(t, "silent client dropped", 3*h.pongWait, func() bool { return members(h, "general") == 1 })
	time.Sleep(2 * h.pongWait)
	if clients(h) != 1 {
		t.Fatalf("clients = %d after pongWait, want only alice", clients(h))
	}
}

func TestCloseDisconnectsClientsAndRefusesNewOnes(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	p := dial(t, url, 1, "alice")
	p.join("general")
	h.Close()
	_, err := p.next(2 * time.Second)
	if !websocket.IsCloseError(err, websocket.CloseNormalClosure) {
		t.Fatalf("after Close: %v, want normal close frame", err)
	}
	late := dial(t, url, 2, "late")
	if _, err := late.next(2 * time.Second); err == nil {
		t.Fatal("client accepted after Close")
	}
}

// Many clients join, chat, leave and disconnect at once; run with -race.
// Every message sent to general reaches every member that stayed.
func TestConcurrentClients(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	const n, msgs = 8, 20
	peers := make([]*peer, n)
	for i := range peers {
		peers[i] = dial(t, url, int64(i+1), fmt.Sprintf("u%d", i))
		peers[i].join("general")
	}
	var wg sync.WaitGroup
	for i, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < msgs; j++ {
				if err := p.conn.WriteJSON(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: fmt.Sprintf("%d-%d", i, j)}); err != nil {
					t.Errorf("write: %v", err)
					return
				}
			}
		}()
	}
	churn := make(chan struct{})
	go func() { // joins and drops unrelated clients meanwhile
		defer close(churn)
		for i := 0; i < 10; i++ {
			conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("%s?id=%d&name=c%d", url, 100+i, i), nil)
			if err != nil {
				t.Errorf("churn dial: %v", err)
				return
			}
			if err := conn.WriteJSON(protocol.ChatMessage{Type: protocol.TypeJoin, Room: "general"}); err != nil {
				t.Errorf("churn join: %v", err)
			}
			conn.Close()
		}
	}()
	for _, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for got := 0; got < n*msgs; {
				m, err := p.next(5 * time.Second)
				if err != nil {
					t.Errorf("read after %d chats: %v", got, err)
					return
				}
				if m.Type == protocol.TypeChat {
					got++
				}
			}
		}()
	}
	wg.Wait()
	<-churn
	waitFor(t, "churn clients removed", 2*time.Second, func() bool { return clients(h) == n })
}

func TestProtocolMessageShape(t *testing.T) {
	b, err := json.Marshal(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "..."})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"type":"chat","room":"general","text":"..."}` {
		t.Fatalf("wire format = %s", b)
	}
}

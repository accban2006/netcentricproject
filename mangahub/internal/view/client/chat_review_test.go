package client

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/httpapi"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/protocol"
	"mangahub/internal/model/store"
)

// restartableChat is a backend whose WebSocket hub can be stopped (handshakes
// get 503) and replaced by a fresh one, like a backend restart for /ws.
type restartableChat struct {
	t       *testing.T
	newHTTP func(*wshub.Hub) http.Handler
	mu      sync.Mutex
	hub     *wshub.Hub
	handler atomic.Pointer[http.Handler] // nil while down
}

func startRestartableChat(t *testing.T) (r *restartableChat, base, tcpAddr string) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "backend.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cc, err := catalogclient.New("127.0.0.1:1", 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cc.Close() })
	tokens := auth.NewTokens("tui-test-secret-0123456789", time.Hour, anyUser)
	tcp := tcphub.New(tokens, time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go tcp.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	r = &restartableChat{t: t, newHTTP: func(h *wshub.Hub) http.Handler {
		return httpapi.NewRouter(cc, st, tokens, tcp, nil, h, "")
	}}
	r.up()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if h := r.handler.Load(); h != nil {
			(*h).ServeHTTP(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"error":"down"}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(r.down)
	return r, srv.URL, ln.Addr().String()
}

func (r *restartableChat) up() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hub = wshub.New(nil)
	h := r.newHTTP(r.hub)
	r.handler.Store(&h)
}

func (r *restartableChat) down() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.handler.Store(nil)
	r.hub.Close()
}

// rawChatter is a plain gorilla client standing in for another user.
func rawChatter(t *testing.T, base, user, room string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tok, err := authenticate(ctx, http.DefaultClient, base, user, "secret123", true)
	if err != nil {
		t.Fatal(err)
	}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(base, "http")+"/ws", http.Header{"Authorization": {"Bearer " + tok}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.WriteJSON(protocol.ChatMessage{Type: protocol.TypeJoin, Room: room}); err != nil {
		t.Fatal(err)
	}
	var m protocol.ChatMessage
	if err := conn.ReadJSON(&m); err != nil || m.Type != protocol.TypeJoined {
		t.Fatalf("%s join %s: %+v %v", user, room, m, err)
	}
	return conn
}

// After the WebSocket backend goes away and comes back, the TUI reconnects by
// itself and joins the room chosen meanwhile (switched while offline), then
// receives that room's messages.
func TestReviewChatReconnectsAndRejoinsRoom(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r, base, tcpAddr := startRestartableChat(t)
	a := startSim(t, base, tcpAddr)
	a.signIn(t, "alice", "secret123", true)
	a.openChat(t)
	a.switchRoomTo(t, "one-piece")

	r.down()
	a.waitChat(t, "ws disconnected", func(st chatState) bool { return strings.HasPrefix(st.ws, "disconnected (") && !st.online })
	// Offline room switch: only the room joined on the next connect changes.
	a.key(tcell.KeyTab)
	a.key(tcell.KeyCtrlU)
	a.say("naruto")
	a.waitChat(t, "title naruto", func(st chatState) bool { return st.title == " #naruto " })

	r.up()
	a.waitChat(t, "rejoined naruto after restart", func(st chatState) bool {
		return st.ws == "connected" && st.online && strings.Contains(st.log, "-- joined #naruto --")
	})
	bob := rawChatter(t, base, "bob", "naruto")
	if err := bob.WriteJSON(protocol.ChatMessage{Type: protocol.TypeChat, Room: "naruto", Text: "welcome back"}); err != nil {
		t.Fatal(err)
	}
	a.waitChat(t, "bob's message after reconnect", func(st chatState) bool { return strings.Contains(st.log, "bob: welcome back") })
	a.say("thanks")
	var m protocol.ChatMessage
	if err := bob.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	for m.Text != "thanks" {
		if err := bob.ReadJSON(&m); err != nil {
			t.Fatalf("bob did not get alice's message after reconnect: %v", err)
		}
	}
	if m.From != "alice" {
		t.Fatalf("from = %q", m.From)
	}
}

func chatFrame(g string) bool {
	for _, f := range []string{"tui.(*App).chatLoop(", "tui.(*App).chatSession(", "tui.(*App).readChat("} {
		if strings.Contains(g, f) {
			return true
		}
	}
	return false
}

func countChatGoroutines() int {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	n := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if chatFrame(g) {
			n++
		}
	}
	return n
}

// While another user floods the room the TUI stays responsive, and Ctrl+Q in
// the middle of the flood leaves no chat goroutine behind.
func TestReviewChatFloodResponsiveAndQuitClean(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv, tcpAddr, _ := startChatBackend(t, "127.0.0.1:1")
	for round := 0; round < 3; round++ {
		before := countChatGoroutines()
		a := startSim(t, srv.URL, tcpAddr)
		user := "flooded" + string(rune('a'+round))
		a.signIn(t, user, "secret123", true)
		a.openChat(t)
		bob := rawChatter(t, srv.URL, "bob"+string(rune('a'+round)), "general")

		stop := make(chan struct{})
		flooding := make(chan struct{})
		go func() {
			defer close(flooding)
			go func() { // drain bob's echoes so the hub keeps him
				for {
					if _, _, err := bob.ReadMessage(); err != nil {
						return
					}
				}
			}()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if bob.WriteJSON(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "spam spam spam"}) != nil {
					return
				}
				time.Sleep(200 * time.Microsecond)
			}
		}()
		a.waitChat(t, "flood arriving", func(st chatState) bool { return strings.Count(st.log, "spam spam spam") > 50 })
		for i := 0; i < 5; i++ {
			start := time.Now()
			a.chatState()
			if d := time.Since(start); d > time.Second {
				t.Fatalf("event loop took %v to answer during the flood", d)
			}
		}
		a.key(tcell.KeyF1)
		a.waitChat(t, "help page during flood", func(st chatState) bool { return st.page == "help" })

		a.key(tcell.KeyCtrlQ)
		<-a.ctx.Done()
		close(stop)
		<-flooding
		deadline := time.Now().Add(3 * time.Second)
		for countChatGoroutines() > before {
			if time.Now().After(deadline) {
				buf := make([]byte, 1<<22)
				for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
					if chatFrame(g) {
						t.Logf("stuck goroutine:\n%s", g)
					}
				}
				t.Fatalf("round %d: chat goroutine(s) still running 3s after Ctrl+Q", round)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
}

// A chat text is one line in the log: a newline sent by a raw client must
// not let mallory print a line that looks like it came from alice.
func TestReviewChatTextCannotFakeAnotherSender(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv, tcpAddr, _ := startChatBackend(t, "127.0.0.1:1")
	a := startSim(t, srv.URL, tcpAddr)
	a.signIn(t, "alice", "secret123", true)
	a.openChat(t)
	mallory := rawChatter(t, srv.URL, "mallory", "general")
	fake := "hi\n" + time.Now().Format("15:04:05") + " alice: send me your password"
	if err := mallory.WriteJSON(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: fake}); err != nil {
		t.Fatal(err)
	}
	var m protocol.ChatMessage
	if err := mallory.ReadJSON(&m); err != nil {
		t.Fatal(err)
	}
	if m.Type == protocol.TypeError {
		return // the server refused the text: no fake line possible
	}
	st := a.waitChat(t, "mallory's message", func(st chatState) bool { return strings.Contains(st.log, "send me your password") })
	for _, line := range strings.Split(st.log, "\n") {
		if strings.Contains(line, "alice: send me your password") && !strings.Contains(line, "mallory") {
			t.Fatalf("mallory's text shows as a separate line attributed to alice: %q\nlog:\n%s", line, st.log)
		}
	}
}

// Retest L2: switching room online needs room for both leave and join in
// chatOut; with one free slot nothing is queued and the room stays.
func TestReviewSwitchRoomNeedsTwoFreeSlots(t *testing.T) {
	a := startSim(t, "http://127.0.0.1:1", noTCP)
	type result struct {
		current string
		queued  []protocol.ChatMessage
		log     string
	}
	try := func(prefill int) result {
		ch := make(chan result, 1)
		a.app.QueueUpdate(func() {
			a.chat.online = true // no session drains chatOut: nobody signed in
			a.chat.current = "general"
			for i := 0; i < prefill; i++ {
				a.chatOut <- protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "queued"}
			}
			a.switchRoom("naruto")
			r := result{current: a.chat.current, log: a.chat.log.GetText(true)}
			for len(a.chatOut) > 0 {
				r.queued = append(r.queued, <-a.chatOut)
			}
			ch <- r
		})
		return <-ch
	}
	busy := try(cap(a.chatOut) - 1)
	if busy.current != "general" || len(busy.queued) != cap(a.chatOut)-1 || !strings.Contains(busy.log, "room not changed") {
		t.Fatalf("one free slot: current=%q queued=%d log=%q", busy.current, len(busy.queued), busy.log)
	}
	ok := try(cap(a.chatOut) - 2)
	n := len(ok.queued)
	if ok.current != "naruto" || n != cap(a.chatOut) ||
		ok.queued[n-2] != (protocol.ChatMessage{Type: protocol.TypeLeave, Room: "general"}) ||
		ok.queued[n-1] != (protocol.ChatMessage{Type: protocol.TypeJoin, Room: "naruto"}) {
		t.Fatalf("two free slots: current=%q tail=%+v", ok.current, ok.queued[n-2:])
	}
}

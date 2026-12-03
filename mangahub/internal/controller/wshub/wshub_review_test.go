package wshub

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"mangahub/internal/model/protocol"
)

// Boundary values of the message contract: the largest valid room and text
// are relayed (multi-byte text counts characters, not bytes), one more is an
// error and the connection stays usable.
func TestReviewRoomAndTextBoundaries(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	a := dial(t, url, 1, "alice")

	room32 := strings.Repeat("r", protocol.MaxRoomLen)
	a.join(room32)
	for _, bad := range []string{room32 + "r", "General", "a b", "phòng", ""} {
		a.send(protocol.ChatMessage{Type: protocol.TypeJoin, Room: bad})
		if m := a.expect(protocol.TypeError); m.Error == "" {
			t.Fatalf("join %q: error without text", bad)
		}
	}

	for _, text := range []string{
		strings.Repeat("漫", protocol.MaxChatLen),          // 3 bytes each
		strings.Repeat("\U0001F600", protocol.MaxChatLen), // 4 bytes each, 2000 bytes
		strings.Repeat("<", protocol.MaxChatLen),          // json.Marshal escapes each as six bytes: 3000 bytes
	} {
		a.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: room32, Text: text})
		if m := a.expect(protocol.TypeChat); m.Text != text || m.From != "alice" {
			t.Fatalf("500-character text not relayed intact: %d chars", len([]rune(m.Text)))
		}
	}
	for name, text := range map[string]string{
		"501 chars":  strings.Repeat("漫", protocol.MaxChatLen+1),
		"blank":      " \t ",
		"empty":      "",
		"only space": strings.Repeat(" ", 10),
	} {
		a.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: room32, Text: text})
		if m := a.expect(protocol.TypeError); m.Room != room32 {
			t.Fatalf("%s: error %+v", name, m)
		}
	}
	a.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: room32, Text: "still open"})
	a.expect(protocol.TypeChat)
}

// Joining a room twice is one membership (no duplicate delivery); a client
// can be in several rooms and leaving one keeps the other.
func TestReviewRejoinAndSeveralRooms(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	a, b := dial(t, url, 1, "alice"), dial(t, url, 2, "bob")
	a.join("general")
	a.join("general")
	a.join("spoilers")
	b.join("general")
	b.join("spoilers")
	if n := members(h, "general"); n != 2 {
		t.Fatalf("general has %d members after a double join, want 2", n)
	}

	b.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "once"})
	b.expect(protocol.TypeChat)
	if m := a.expect(protocol.TypeChat); m.Room != "general" || m.Text != "once" {
		t.Fatalf("got %+v", m)
	}
	b.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "spoilers", Text: "second room"})
	b.expect(protocol.TypeChat)
	if m := a.expect(protocol.TypeChat); m.Room != "spoilers" || m.Text != "second room" {
		t.Fatalf("double join delivered twice or lost a room: got %+v", m)
	}

	a.send(protocol.ChatMessage{Type: protocol.TypeLeave, Room: "general"})
	a.expect(protocol.TypeLeft)
	b.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "after leave"})
	b.expect(protocol.TypeChat)
	b.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "spoilers", Text: "still in spoilers"})
	b.expect(protocol.TypeChat)
	if m := a.expect(protocol.TypeChat); m.Text != "still in spoilers" {
		t.Fatalf("after leaving general alice got %+v, want the spoilers message", m)
	}
}

// A client that never reads is dropped once it falls behind, and it neither
// blocks the sender nor costs a reading client any message.
func TestReviewSlowClientIsDroppedWithoutBlockingOthers(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	sender, reader, slow := dial(t, url, 1, "alice"), dial(t, url, 2, "bob"), dial(t, url, 3, "sloth")
	for _, p := range []*peer{sender, reader, slow} {
		p.join("general")
	}
	// slow stops reading from here on.

	const n = 3000
	text := strings.Repeat("x", protocol.MaxChatLen)
	got := make(chan int, 1)
	go func() {
		count := 0
		for count < n {
			m, err := reader.next(10 * time.Second)
			if err != nil {
				break
			}
			if m.Type == protocol.TypeChat {
				count++
			}
		}
		got <- count
	}()
	start := time.Now()
	for i := 0; i < n; i++ {
		sender.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: text})
		// The sender reads its own echo, which paces it like a real client.
		if _, err := sender.next(10 * time.Second); err != nil {
			t.Fatalf("sender blocked or dropped at message %d after %v: %v", i, time.Since(start), err)
		}
	}
	if c := <-got; c != n {
		t.Fatalf("reading client got %d of %d messages", c, n)
	}
	waitFor(t, "slow client dropped", 15*time.Second, func() bool { return members(h, "general") == 2 })
	t.Logf("%d messages of %d bytes in %v; slow client dropped", n, len(text), time.Since(start))
}

// Clients join, leave, chat and disconnect while Close runs; with -race this
// shows no data race and no send on a closed channel (which would panic).
func TestReviewCloseDuringTraffic(t *testing.T) {
	for round := 0; round < 5; round++ {
		h := New(nil)
		url := startHub(t, h)
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("%s?id=%d&name=u%d", url, i+1, i), nil)
			if err != nil {
				t.Fatal(err)
			}
			wg.Add(2)
			go func() { // reader
				defer wg.Done()
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			}()
			go func() { // writer
				defer wg.Done()
				defer conn.Close()
				rooms := []string{"general", "spoilers"}
				for j := 0; ; j++ {
					r := rooms[j%2]
					for _, m := range []protocol.ChatMessage{
						{Type: protocol.TypeJoin, Room: r},
						{Type: protocol.TypeChat, Room: r, Text: "hi"},
						{Type: protocol.TypeLeave, Room: rooms[(j+1)%2]},
					} {
						if conn.WriteJSON(m) != nil {
							return
						}
					}
				}
			}()
		}
		time.Sleep(50 * time.Millisecond)
		h.Close()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatalf("round %d: clients still connected 10s after Close", round)
		}
		if n := clients(h); n != 0 {
			t.Fatalf("round %d: %d clients registered after Close", round, n)
		}
	}
}

func hubGoroutines() int {
	buf := make([]byte, 1<<22)
	buf = buf[:runtime.Stack(buf, true)]
	n := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "wshub.(*Hub).writePump(") || strings.Contains(g, "wshub.(*Hub).readPump(") {
			n++
		}
	}
	return n
}

// Every disconnect, clean or abrupt, ends both pumps of that client.
func TestReviewNoPumpLeftAfterDisconnect(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	before := hubGoroutines()
	for i := 0; i < 10; i++ {
		p := dial(t, url, int64(i+1), fmt.Sprintf("u%d", i))
		p.join("general")
		if i%2 == 0 {
			if err := p.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "")); err != nil {
				t.Fatal(err)
			}
		}
		p.conn.NetConn().Close() // abrupt for odd i
	}
	waitFor(t, "hub empty", 5*time.Second, func() bool { return clients(h) == 0 })
	waitFor(t, "pumps stopped", 5*time.Second, func() bool { return hubGoroutines() <= before })
	if n := members(h, "general"); n != 0 {
		t.Fatalf("room general still has %d members", n)
	}
}

// A binary frame is read like a text frame; documented here so the behaviour
// is visible (the contract only names JSON text messages).
func TestReviewBinaryFrameIsHandledLikeText(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	a := dial(t, url, 1, "alice")
	if err := a.conn.WriteMessage(websocket.BinaryMessage, []byte(`{"type":"join","room":"general"}`)); err != nil {
		t.Fatal(err)
	}
	a.expect(protocol.TypeJoined)
}

// Retest R1: a newline or ESC in the text is refused by the control-character
// rule (not as invalid JSON), and the connection stays open.
func TestReviewControlCharactersRefused(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	a := dial(t, url, 1, "alice")
	a.join("general")
	for _, raw := range []string{
		`{"type":"chat","room":"general","text":"hi\n12:00:00 bob: fake line"}`,
		`{"type":"chat","room":"general","text":"\u001b[2Jcleared"}`,
		`{"type":"chat","room":"general","text":"carriage\rreturn"}`,
	} {
		if err := a.conn.WriteMessage(websocket.TextMessage, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if m := a.expect(protocol.TypeError); !strings.Contains(m.Error, "control characters") || m.Room != "general" {
			t.Fatalf("%s: got %+v, want the control-character error", raw, m)
		}
	}
	a.send(protocol.ChatMessage{Type: protocol.TypeChat, Room: "general", Text: "still open"})
	a.expect(protocol.TypeChat)
}

// Retest L1: 500 characters JSON-escaped as surrogate pairs (about 6 KB) are
// accepted; a frame above the 8192-byte limit still closes the connection.
func TestReviewEscapedTextFitsFrameLimit(t *testing.T) {
	h := New(nil)
	url := startHub(t, h)
	a := dial(t, url, 1, "alice")
	a.join("general")
	esc := strings.Repeat(`\`+`ud83d`+`\`+`ude00`, protocol.MaxChatLen)
	frame := `{"type":"chat","room":"general","text":"` + esc + `"}`
	if err := a.conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
		t.Fatal(err)
	}
	if m := a.expect(protocol.TypeChat); len([]rune(m.Text)) != protocol.MaxChatLen {
		t.Fatalf("%d-byte frame: got %d characters", len(frame), len([]rune(m.Text)))
	}

	big := `{"type":"chat","room":"general","text":"` + strings.Repeat("x", maxFrame) + `"}`
	if err := a.conn.WriteMessage(websocket.TextMessage, []byte(big)); err != nil {
		t.Fatal(err)
	}
	_, err := a.next(2 * time.Second)
	if !websocket.IsCloseError(err, websocket.CloseMessageTooBig) {
		t.Fatalf("%d-byte frame: err = %v, want close 1009", len(big), err)
	}
	waitFor(t, "oversized client removed", 2*time.Second, func() bool { return clients(h) == 0 })
}

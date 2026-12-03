package client

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gin-gonic/gin"
)

type chatState struct {
	page, ws, title, log, input string
	online                      bool
}

func (s simApp) chatState() chatState {
	ch := make(chan chatState, 1)
	s.app.QueueUpdate(func() {
		c := &s.chat
		st := chatState{ws: s.wsState, title: c.log.GetTitle(), log: c.log.GetText(true), input: c.input.GetText(), online: c.online}
		st.page, _ = s.pages.GetFrontPage()
		ch <- st
	})
	return <-ch
}

func (s simApp) waitChat(t *testing.T, what string, ok func(chatState) bool) chatState {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := s.chatState()
		if ok(st) {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s; state=%+v", what, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (s simApp) openChat(t *testing.T) {
	t.Helper()
	s.key(tcell.KeyF4)
	s.waitChat(t, "joined general", func(st chatState) bool {
		return st.page == "chat" && st.ws == "connected" && strings.Contains(st.log, "-- joined #general --")
	})
}

func (s simApp) say(text string) {
	s.typeText(text)
	s.key(tcell.KeyEnter)
}

// switchRoomTo uses the Room field: Tab to it, clear it, type, Enter.
func (s simApp) switchRoomTo(t *testing.T, room string) {
	t.Helper()
	s.key(tcell.KeyTab)
	s.key(tcell.KeyCtrlU)
	s.say(room)
	s.waitChat(t, "joined "+room, func(st chatState) bool {
		return st.title == " #"+room+" " && strings.Contains(st.log, "-- joined #"+room+" --")
	})
}

// The F05 demo: Alice and Bob in general see each other's messages at once;
// Charlie in another room sees none of them, and Alice sees none of his.
// Bob quitting does not stop the room.
func TestChatBetweenTUIs(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv, tcpAddr := startBackend(t, "127.0.0.1:1")
	alice, bob, charlie := startSim(t, srv.URL, tcpAddr), startSim(t, srv.URL, tcpAddr), startSim(t, srv.URL, tcpAddr)
	for name, s := range map[string]simApp{"alice": alice, "bob": bob, "charlie": charlie} {
		s.signIn(t, name, "secret123", true)
		s.openChat(t)
	}
	charlie.switchRoomTo(t, "spoilers")

	alice.say("hello bob")
	for _, s := range []simApp{alice, bob} {
		s.waitChat(t, "alice's message", func(st chatState) bool { return strings.Contains(st.log, "alice: hello bob") })
	}
	if st := alice.chatState(); st.input != "" {
		t.Fatalf("input not cleared after send: %q", st.input)
	}
	bob.say("hi alice")
	alice.waitChat(t, "bob's reply", func(st chatState) bool { return strings.Contains(st.log, "bob: hi alice") })

	charlie.say("spoiler alert")
	charlie.waitChat(t, "own message in spoilers", func(st chatState) bool { return strings.Contains(st.log, "charlie: spoiler alert") })
	time.Sleep(200 * time.Millisecond)
	if st := charlie.chatState(); strings.Contains(st.log, "hello bob") || strings.Contains(st.log, "hi alice") {
		t.Fatalf("charlie in spoilers saw general:\n%s", st.log)
	}
	for _, s := range []simApp{alice, bob} {
		if st := s.chatState(); strings.Contains(st.log, "spoiler") {
			t.Fatalf("general member saw spoilers:\n%s", st.log)
		}
	}

	bob.quit()
	alice.say("still here")
	alice.waitChat(t, "chat after bob quit", func(st chatState) bool { return strings.Contains(st.log, "alice: still here") })

	// Invalid input is refused in the client with a visible message.
	alice.switchRoomToInvalid(t, "Bad Room!")
}

func (s simApp) switchRoomToInvalid(t *testing.T, room string) {
	t.Helper()
	s.key(tcell.KeyTab)
	s.key(tcell.KeyCtrlU)
	s.say(room)
	st := s.waitChat(t, "room error", func(st chatState) bool { return strings.Contains(st.log, "Room must be") })
	if st.title != " #general " {
		t.Fatalf("title = %q after invalid room, want #general", st.title)
	}
}

// When the backend drops the WebSocket, the status bar says so and sending is
// refused with a visible message instead of hanging.
func TestChatDisconnectShownInStatus(t *testing.T) {
	gin.SetMode(gin.TestMode)
	srv, tcpAddr, hub := startChatBackend(t, "127.0.0.1:1")
	a := startSim(t, srv.URL, tcpAddr)
	a.signIn(t, "alice", "secret123", true)
	a.openChat(t)
	a.switchRoomTo(t, "one-piece")

	hub.Close() // drops every connection and refuses new ones
	a.waitChat(t, "ws disconnected", func(st chatState) bool {
		return strings.HasPrefix(st.ws, "disconnected (") && !st.online
	})
	a.say("anyone?")
	a.waitChat(t, "send refused", func(st chatState) bool { return strings.Contains(st.log, "Not connected to chat") })
}

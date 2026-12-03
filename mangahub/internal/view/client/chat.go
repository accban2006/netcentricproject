package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/gorilla/websocket"
	"github.com/rivo/tview"

	"mangahub/internal/model/protocol"
)

const maxChatLines = 500

// chat is the Discussion screen. Its fields belong to the UI goroutine.
type chat struct {
	room    *tview.InputField
	log     *tview.TextView
	input   *tview.InputField
	current string // room this client is in (or joins on the next connect)
	online  bool   // a WebSocket session is up
}

func (a *App) newChatPage() tview.Primitive {
	c := &a.chat
	c.current = protocol.DefaultRoom
	c.room = tview.NewInputField().SetLabel("Room ").SetText(c.current).SetFieldWidth(protocol.MaxRoomLen + 1).
		SetFieldBackgroundColor(tcell.ColorDarkSlateGray)
	c.room.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			a.switchRoom(strings.TrimSpace(c.room.GetText()))
		}
	})
	c.log = tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetMaxLines(maxChatLines)
	panel(c.log.Box, "#"+c.current)
	c.input = tview.NewInputField().SetLabel("Message ").SetFieldBackgroundColor(tcell.ColorDarkSlateGray)
	c.input.SetDoneFunc(func(key tcell.Key) {
		if key == tcell.KeyEnter {
			a.sendChat()
		}
	})
	// Tab moves between the two fields.
	for _, f := range []*tview.InputField{c.room, c.input} {
		f.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
			if ev.Key() == tcell.KeyTab || ev.Key() == tcell.KeyBacktab {
				if c.room.HasFocus() {
					a.app.SetFocus(c.input)
				} else {
					a.app.SetFocus(c.room)
				}
				return nil
			}
			return ev
		})
	}
	hint := tview.NewTextView().SetText(" Enter: send (Message) or switch room (Room: a-z 0-9 - _). Tab: other field.")
	page := tview.NewFlex().SetDirection(tview.FlexRow).
		AddItem(c.room, 1, 0, false).
		AddItem(c.log, 0, 1, false).
		AddItem(c.input, 1, 0, true).
		AddItem(hint, 1, 0, false)
	panel(page.Box, "Discussion (WebSocket)")
	return page
}

func (a *App) showChat() {
	a.pages.SwitchToPage("chat")
	a.app.SetFocus(a.chat.input)
}

// chatLine runs on the UI goroutine. It scrolls here, not in SetChangedFunc,
// because tview calls that handler from another goroutine.
func (a *App) chatLine(format string, args ...any) {
	fmt.Fprintf(a.chat.log, "\n"+format, args...)
	a.chat.log.ScrollToEnd()
}

// queueChat hands m to the WebSocket session goroutine without blocking the UI.
func (a *App) queueChat(m protocol.ChatMessage) bool {
	select {
	case a.chatOut <- m:
		return true
	default:
		a.chatLine("[red]Chat is busy, message not sent.[-]")
		return false
	}
}

func (a *App) sendChat() {
	c := &a.chat
	text := strings.TrimSpace(c.input.GetText())
	switch {
	case text == "":
		return
	case !c.online:
		a.chatLine("[red]Not connected to chat (%s); message not sent.[-]", tview.Escape(a.wsState))
		return
	case !protocol.ValidChatText(text):
		a.chatLine("[red]A message has at most %d characters.[-]", protocol.MaxChatLen)
		return
	}
	if a.queueChat(protocol.ChatMessage{Type: protocol.TypeChat, Room: c.current, Text: text}) {
		c.input.SetText("")
	}
}

// switchRoom leaves the current room and joins room. Offline, it only
// changes the room the next connection joins.
func (a *App) switchRoom(room string) {
	c := &a.chat
	if !protocol.ValidRoom(room) {
		a.chatLine("[red]Room must be 1-%d characters a-z, 0-9, - or _.[-]", protocol.MaxRoomLen)
		return
	}
	if room == c.current {
		return
	}
	if c.online {
		// Only this goroutine sends on chatOut, so free space cannot shrink before both sends.
		if cap(a.chatOut)-len(a.chatOut) < 2 {
			a.chatLine("[red]Chat is busy, room not changed.[-]")
			return
		}
		a.queueChat(protocol.ChatMessage{Type: protocol.TypeLeave, Room: c.current})
		a.queueChat(protocol.ChatMessage{Type: protocol.TypeJoin, Room: room})
	}
	c.current = room
	c.log.Clear()
	c.log.SetTitle(" #" + room + " ")
	a.chatLine("[yellow]Joining #%s...[-]", room)
	a.app.SetFocus(c.input)
}

// applyChat shows one server message; it runs on the UI goroutine.
func (a *App) applyChat(m protocol.ChatMessage) {
	c := &a.chat
	switch m.Type {
	case protocol.TypeJoined:
		if m.Room == c.current {
			c.log.Clear() // the room's history follows; a rejoin after reconnect must not show it twice
			a.chatLine("[green]-- joined #%s --[-]", m.Room)
		}
	case protocol.TypeChat:
		if m.Room == c.current { // drops messages of a room left a moment ago
			at, err := time.Parse(time.RFC3339, m.At)
			if err != nil {
				at = time.Now()
			}
			a.chatLine("[gray]%s[-] [::b]%s[::-]: %s", at.Local().Format("01-02 15:04"), tview.Escape(m.From), tview.Escape(m.Text))
		}
	case protocol.TypeError:
		a.chatLine("[red]%s[-]", tview.Escape(m.Error))
	}
}

func (a *App) setWSState(state string, online bool) {
	a.ui(func() {
		a.wsState = state
		a.chat.online = online
		a.renderStatus()
	})
}

// chatLoop keeps one WebSocket session open for the signed-in user. A lost
// connection is retried with capped exponential backoff until ctx ends. It
// runs off the UI goroutine.
func (a *App) chatLoop(ctx context.Context, token string) {
	backoff := minTCPBackoff
	for {
		connected, err := a.chatSession(ctx, token)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = minTCPBackoff
		}
		a.setWSState(fmt.Sprintf("disconnected (%v, retry in %v)", err, backoff), false)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(2*backoff, maxTCPBackoff)
	}
}

// chatSession runs one connection: this goroutine owns every write and
// readChat owns every read. It returns once both have stopped.
func (a *App) chatSession(ctx context.Context, token string) (connected bool, err error) {
	d := websocket.Dialer{HandshakeTimeout: httpTimeout}
	conn, resp, err := d.DialContext(ctx, a.wsURL, http.Header{"Authorization": {"Bearer " + token}})
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return false, errors.New("token rejected, sign in again")
		}
		return false, errors.New("server unreachable")
	}
	defer conn.Close()
	for drained := false; !drained; { // drop sends queued for a connection that is gone
		select {
		case <-a.chatOut:
		default:
			drained = true
		}
	}
	readErr := make(chan error, 1)
	go func() { readErr <- a.readChat(conn) }()
	a.ui(func() {
		a.wsState = "connected"
		a.chat.online = true
		a.renderStatus()
		a.queueChat(protocol.ChatMessage{Type: protocol.TypeJoin, Room: a.chat.current})
	})
	for {
		select {
		case err := <-readErr:
			return true, err
		case m := <-a.chatOut:
			if err := conn.SetWriteDeadline(time.Now().Add(httpTimeout)); err == nil {
				err = conn.WriteJSON(m)
			}
			if err != nil {
				conn.Close()
				<-readErr
				return true, errors.New("connection lost")
			}
		case <-ctx.Done():
			conn.Close() // unblocks readChat
			<-readErr
			return true, ctx.Err()
		}
	}
}

// readChat applies server messages until the connection ends. Gorilla answers
// the server's pings while this read is running.
func (a *App) readChat(conn *websocket.Conn) error {
	for {
		_, data, err := conn.ReadMessage()
		if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
			return errors.New("server closed the connection")
		}
		if err != nil {
			return errors.New("connection lost")
		}
		var m protocol.ChatMessage
		if json.Unmarshal(data, &m) != nil {
			continue // not a JSON object: ignore it rather than drop the session
		}
		a.ui(func() { a.applyChat(m) })
	}
}

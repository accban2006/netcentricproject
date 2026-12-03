// Package wshub is the WebSocket discussion hub of the server. Each client
// has a readPump and a writePump; the hub keeps room membership and relays a
// chat message only to clients that joined its room. Callers authenticate
// the request before ServeWS upgrades it.
package wshub

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"mangahub/internal/model/chatlog"
	"mangahub/internal/model/protocol"
)

const (
	defaultPongWait = 30 * time.Second
	writeWait       = 5 * time.Second
	sendBuffer      = 256  // queued frames per client (~150 KB at most); a client that falls further behind is dropped
	maxFrame        = 8192 // bytes; fits a 500-character text even when every character is JSON-escaped as a \uXXXX surrogate pair
	historyLen      = 50   // messages replayed to a client that joins a room
	historyWait     = 2 * time.Second
)

type client struct {
	conn  *websocket.Conn
	send  chan []byte // closed by the hub when the client is removed
	user  int64
	name  string
	rooms map[string]bool // guarded by Hub.mu
}

// Hub fields after mu are guarded by it.
type Hub struct {
	upgrader websocket.Upgrader
	pongWait time.Duration // a client that answers no ping within pongWait is dropped
	history  *chatlog.Log  // nil: chat is relayed but not saved

	mu      sync.Mutex
	clients map[*client]bool
	rooms   map[string]map[*client]bool // room -> members
	closed  bool
}

// New returns a hub that saves every chat message to history before relaying
// it and replays a room's recent history on join. history may be nil.
func New(history *chatlog.Log) *Hub {
	return &Hub{
		upgrader: websocket.Upgrader{Error: jsonError},
		pongWait: defaultPongWait,
		history:  history,
		clients:  map[*client]bool{},
		rooms:    map[string]map[*client]bool{},
	}
}

// jsonError keeps failed upgrades (not a WebSocket request, bad Origin) JSON like every other response.
func jsonError(w http.ResponseWriter, _ *http.Request, status int, reason error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(map[string]string{"error": reason.Error()}); err != nil {
		log.Printf("ws: write upgrade error: %v", err)
	}
}

// ServeWS upgrades an already authenticated request and serves the
// connection until it ends. userID and username must come from a verified JWT.
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request, userID int64, username string) {
	conn, err := h.upgrader.Upgrade(w, r, nil)
	if err != nil {
		log.Printf("ws %s: upgrade for user %d failed: %v", r.RemoteAddr, userID, err)
		return
	}
	c := &client{conn: conn, send: make(chan []byte, sendBuffer), user: userID, name: username, rooms: map[string]bool{}}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		logClose(conn)
		return
	}
	h.clients[c] = true
	h.mu.Unlock()
	log.Printf("ws %s: user %d (%s) connected", conn.RemoteAddr(), userID, username)
	go h.writePump(c)
	h.readPump(c)
}

// Close disconnects every client and refuses new ones; used on shutdown
// because http.Server.Shutdown does not track upgraded connections.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for c := range h.clients {
		h.removeLocked(c)
	}
}

// readPump handles one client message per frame. It owns all reads of conn
// and removes the client when the connection ends or misses a pong.
func (h *Hub) readPump(c *client) {
	defer h.unregister(c)
	c.conn.SetReadLimit(maxFrame)
	extend := func(string) error { return c.conn.SetReadDeadline(time.Now().Add(h.pongWait)) }
	if err := extend(""); err != nil {
		log.Printf("ws %s: set read deadline: %v", c.conn.RemoteAddr(), err)
		return
	}
	c.conn.SetPongHandler(extend)
	for {
		_, data, err := c.conn.ReadMessage()
		if err != nil {
			if !websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) && !errors.Is(err, websocket.ErrCloseSent) && !errors.Is(err, net.ErrClosed) {
				log.Printf("ws %s: user %d read: %v", c.conn.RemoteAddr(), c.user, err)
			}
			return
		}
		var m protocol.ChatMessage
		if json.Unmarshal(data, &m) != nil {
			h.reply(c, protocol.ChatMessage{Type: protocol.TypeError, Error: "invalid JSON message"})
			continue
		}
		if !protocol.ValidRoom(m.Room) {
			h.reply(c, protocol.ChatMessage{Type: protocol.TypeError, Room: m.Room, Error: "room must be 1-32 characters a-z, 0-9, - or _"})
			continue
		}
		switch m.Type {
		case protocol.TypeJoin:
			h.join(c, m.Room)
		case protocol.TypeLeave:
			h.leave(c, m.Room)
		case protocol.TypeChat:
			if !protocol.ValidChatText(m.Text) {
				h.reply(c, protocol.ChatMessage{Type: protocol.TypeError, Room: m.Room, Error: "text must be 1-500 characters with no control characters"})
				continue
			}
			h.broadcast(c, protocol.ChatMessage{Type: protocol.TypeChat, Room: m.Room, Text: m.Text, From: c.name})
		default:
			h.reply(c, protocol.ChatMessage{Type: protocol.TypeError, Room: m.Room, Error: "unknown message type"})
		}
	}
}

// writePump owns all writes of conn: queued frames and the keep-alive ping.
// It closes conn when the hub closes send or a write fails.
func (h *Hub) writePump(c *client) {
	ping := time.NewTicker(h.pongWait * 9 / 10)
	defer ping.Stop()
	defer logClose(c.conn)
	for {
		select {
		case b, ok := <-c.send:
			if err := c.conn.SetWriteDeadline(time.Now().Add(writeWait)); err != nil {
				return
			}
			if !ok {
				// Best effort: the peer may already be gone.
				_ = c.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
				return
			}
			if err := c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
				log.Printf("ws %s: user %d write: %v", c.conn.RemoteAddr(), c.user, err)
				return
			}
		case <-ping.C:
			if err := c.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeWait)); err != nil {
				log.Printf("ws %s: user %d ping: %v", c.conn.RemoteAddr(), c.user, err)
				return
			}
		}
	}
}

func (h *Hub) unregister(c *client) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.removeLocked(c)
}

// removeLocked drops c from the hub and every room and closes its send
// channel, which makes writePump close the connection. It is a no-op for a
// client already removed.
func (h *Hub) removeLocked(c *client) {
	if !h.clients[c] {
		return
	}
	delete(h.clients, c)
	for room := range c.rooms {
		delete(h.rooms[room], c)
		if len(h.rooms[room]) == 0 {
			delete(h.rooms, room)
		}
	}
	close(c.send)
	log.Printf("ws %s: user %d (%s) disconnected", c.conn.RemoteAddr(), c.user, c.name)
}

// queueLocked never blocks: a client whose buffer is full is too slow and is removed.
func (h *Hub) queueLocked(c *client, b []byte) {
	select {
	case c.send <- b:
	default:
		log.Printf("ws %s: user %d send buffer full; dropping client", c.conn.RemoteAddr(), c.user)
		h.removeLocked(c)
	}
}

func (h *Hub) reply(c *client, m protocol.ChatMessage) {
	b, err := json.Marshal(m)
	if err != nil {
		log.Printf("ws: encode %s: %v", m.Type, err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.clients[c] {
		h.queueLocked(c, b)
	}
}

// join adds c to room, then sends joined and the room's recent history.
// Reading history and joining under one lock hold means every message is
// either in that history or relayed live to c, never both and never neither.
func (h *Hub) join(c *client, room string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.clients[c] {
		return
	}
	var past []protocol.ChatMessage
	if h.history != nil {
		ctx, cancel := context.WithTimeout(context.Background(), historyWait)
		var err error
		past, err = h.history.Recent(ctx, room, historyLen)
		cancel()
		if err != nil {
			log.Printf("ws %s: user %d history of %s: %v", c.conn.RemoteAddr(), c.user, room, err)
		}
	}
	c.rooms[room] = true
	if h.rooms[room] == nil {
		h.rooms[room] = map[*client]bool{}
	}
	h.rooms[room][c] = true
	for _, m := range append([]protocol.ChatMessage{{Type: protocol.TypeJoined, Room: room}}, past...) {
		b, err := json.Marshal(m)
		if err != nil {
			log.Printf("ws: encode %s: %v", m.Type, err)
			return
		}
		if !h.clients[c] { // queueLocked dropped a client that is too slow
			return
		}
		h.queueLocked(c, b)
	}
}

func (h *Hub) leave(c *client, room string) {
	h.mu.Lock()
	member := h.clients[c] && c.rooms[room]
	if member {
		delete(c.rooms, room)
		delete(h.rooms[room], c)
		if len(h.rooms[room]) == 0 {
			delete(h.rooms, room)
		}
	}
	h.mu.Unlock()
	if !member {
		h.reply(c, protocol.ChatMessage{Type: protocol.TypeError, Room: room, Error: "not in room " + room})
		return
	}
	h.reply(c, protocol.ChatMessage{Type: protocol.TypeLeft, Room: room})
}

// broadcast saves m and relays it to every member of m.Room, the sender
// included, but only if the sender is a member: the room field of a client
// message is not trusted. A message that cannot be saved is not relayed.
// shortcut: the SQLite write happens under h.mu so join sees history and live
// messages in order; fine for chat-sized traffic, move to per-room sequencing if it grows.
func (h *Hub) broadcast(c *client, m protocol.ChatMessage) {
	h.mu.Lock()
	member := h.clients[c] && c.rooms[m.Room]
	saved := true
	if member && h.history != nil {
		ctx, cancel := context.WithTimeout(context.Background(), historyWait)
		var err error
		m, err = h.history.Save(ctx, c.user, m)
		cancel()
		if err != nil {
			log.Printf("ws %s: user %d: %v", c.conn.RemoteAddr(), c.user, err)
			saved = false
		}
	}
	if member && saved {
		b, err := json.Marshal(m)
		if err != nil {
			log.Printf("ws: encode chat: %v", err)
		} else {
			for to := range h.rooms[m.Room] {
				h.queueLocked(to, b)
			}
		}
	}
	h.mu.Unlock()
	switch {
	case !member:
		h.reply(c, protocol.ChatMessage{Type: protocol.TypeError, Room: m.Room, Error: "join room " + m.Room + " before sending to it"})
	case !saved:
		h.reply(c, protocol.ChatMessage{Type: protocol.TypeError, Room: m.Room, Error: "message not saved, try again"})
	}
}

func logClose(conn *websocket.Conn) {
	if err := conn.Close(); err != nil {
		log.Printf("ws %s: close: %v", conn.RemoteAddr(), err)
	}
}

// Package tcphub is the TCP progress-sync listener of the server. Each client
// session keeps one connection open; the HTTP API publishes progress events
// to the other sessions of the same user through the Hub.
package tcphub

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"mangahub/internal/controller/auth"
	"mangahub/internal/model/protocol"
)

const (
	maxAcceptBackoff = time.Second
	sendBuffer       = 16 // queued events per session before it counts as stuck
	writeTimeout     = 5 * time.Second
)

type session struct {
	id   string
	user int64
	conn net.Conn
	send chan []byte
	done chan struct{} // closed when the read loop ends; stops writePump
}

// Hub tracks authenticated sessions per user. All fields after mu are
// guarded by it.
type Hub struct {
	tokens       *auth.Tokens
	authTimeout  time.Duration
	writeTimeout time.Duration // bounds every write; a field so tests can shorten it

	mu       sync.Mutex
	sessions map[int64]map[string]*session // user ID -> session ID -> session
}

// New returns a Hub that closes a connection whose first line is not a valid
// auth message within authTimeout.
func New(tokens *auth.Tokens, authTimeout time.Duration) *Hub {
	return &Hub{tokens: tokens, authTimeout: authTimeout, writeTimeout: writeTimeout, sessions: map[int64]map[string]*session{}}
}

// Serve accepts connections until ln is closed, then closes every session and
// returns nil. Other accept errors (e.g. out of file descriptors) are logged
// and retried with backoff.
func (h *Hub) Serve(ln net.Listener) error {
	var backoff time.Duration
	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				h.closeAll()
				return nil
			}
			backoff = min(max(2*backoff, 5*time.Millisecond), maxAcceptBackoff)
			log.Printf("tcp: accept on %s: %v; retrying in %v", ln.Addr(), err, backoff)
			// No ctx here: a close during the sleep is seen by the next Accept, so shutdown waits at most maxAcceptBackoff.
			time.Sleep(backoff)
			continue
		}
		backoff = 0
		go h.handle(conn)
	}
}

// Publish queues ev for every session of userID except exceptSession and
// returns how many sessions it was queued for. It never blocks: a session
// whose queue is full is disconnected instead.
func (h *Hub) Publish(userID int64, exceptSession string, ev protocol.ProgressUpdated) int {
	ev.Type = protocol.TypeProgressUpdated
	line, err := json.Marshal(ev)
	if err != nil {
		log.Printf("tcp: encode event for user %d: %v", userID, err)
		return 0
	}
	line = append(line, '\n')
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for id, s := range h.sessions[userID] {
		if id == exceptSession {
			continue
		}
		select {
		case s.send <- line:
			n++
		default:
			log.Printf("tcp: session %s of user %d (%s) is not reading; disconnecting", id, userID, s.conn.RemoteAddr())
			s.conn.Close() // the read loop then unregisters it
		}
	}
	return n
}

// SessionCount reports the authenticated sessions of userID.
func (h *Hub) SessionCount(userID int64) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.sessions[userID])
}

func (h *Hub) handle(conn net.Conn) {
	addr := conn.RemoteAddr()
	defer conn.Close()
	r := protocol.NewTCPReader(conn)

	if err := conn.SetReadDeadline(time.Now().Add(h.authTimeout)); err != nil {
		log.Printf("tcp %s: set auth deadline: %v", addr, err)
		return
	}
	line, err := protocol.ReadTCPLine(r)
	if err != nil {
		log.Printf("tcp %s: closed before auth: %v", addr, err)
		return
	}
	var msg protocol.TCPAuth
	if err := json.Unmarshal(line, &msg); err != nil || msg.Type != protocol.TypeAuth {
		h.reject(conn, "first message must be {\"type\":\"auth\",\"token\":...}")
		return
	}
	userID, err := h.tokens.Parse(msg.Token)
	if err != nil {
		h.reject(conn, "invalid or expired token")
		return
	}

	s := &session{id: rand.Text(), user: userID, conn: conn, send: make(chan []byte, sendBuffer), done: make(chan struct{})}
	// The ack is written before the session is registered, so it is always the first line the client reads.
	if err := h.writeJSON(conn, protocol.TCPAuthResult{Type: protocol.TypeAuthOK, SessionID: s.id}); err != nil {
		log.Printf("tcp %s: send auth ack: %v", addr, err)
		return
	}
	if err := conn.SetReadDeadline(time.Time{}); err != nil {
		log.Printf("tcp %s: clear deadline: %v", addr, err)
		return
	}
	h.add(s)
	log.Printf("tcp %s: user %d authenticated, session %s", addr, userID, s.id)
	defer h.remove(s)
	defer close(s.done)
	go s.writePump(h.writeTimeout)

	// Clients send nothing after auth; reading only detects the disconnect.
	for {
		if _, err := protocol.ReadTCPLine(r); err != nil {
			log.Printf("tcp %s: session %s of user %d ended: %v", addr, s.id, userID, err)
			return
		}
	}
}

func (h *Hub) reject(conn net.Conn, reason string) {
	log.Printf("tcp %s: rejected: %s", conn.RemoteAddr(), reason)
	if err := h.writeJSON(conn, protocol.TCPAuthResult{Type: protocol.TypeError, Error: reason}); err != nil {
		log.Printf("tcp %s: send rejection: %v", conn.RemoteAddr(), err)
	}
}

func (h *Hub) add(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions[s.user] == nil {
		h.sessions[s.user] = map[string]*session{}
	}
	h.sessions[s.user][s.id] = s
}

func (h *Hub) remove(s *session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.sessions[s.user], s.id)
	if len(h.sessions[s.user]) == 0 {
		delete(h.sessions, s.user)
	}
}

func (h *Hub) closeAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, byID := range h.sessions {
		for _, s := range byID {
			s.conn.Close()
		}
	}
}

// writePump is the only writer after the auth ack. A failed write closes the
// connection, which ends the read loop and unregisters the session.
func (s *session) writePump(timeout time.Duration) {
	for {
		select {
		case <-s.done:
			return
		case line := <-s.send:
			err := s.conn.SetWriteDeadline(time.Now().Add(timeout))
			if err == nil {
				_, err = s.conn.Write(line)
			}
			if err != nil {
				log.Printf("tcp %s: write to session %s: %v", s.conn.RemoteAddr(), s.id, err)
				s.conn.Close()
				return
			}
		}
	}
}

func (h *Hub) writeJSON(conn net.Conn, v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	if err := conn.SetWriteDeadline(time.Now().Add(h.writeTimeout)); err != nil {
		return fmt.Errorf("set write deadline: %w", err)
	}
	if _, err := conn.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

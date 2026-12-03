// Package udpnotify is the UDP chapter-notification listener of the server.
// A client subscribes from its UDP socket with its JWT; the source address of
// that datagram is where new_chapter events are sent. Delivery is
// best-effort: nothing is acknowledged or resent.
package udpnotify

import (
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

// readBuffer is larger than protocol.MaxDatagram so an oversized datagram is
// seen as oversized instead of silently truncated to a valid-looking size.
const readBuffer = 2048

type subscriber struct {
	addr    *net.UDPAddr
	user    int64
	expires time.Time
}

// Server owns the server's UDP socket. Fields after mu are guarded by it.
type Server struct {
	conn   *net.UDPConn
	tokens *auth.Tokens
	ttl    time.Duration // a subscription not refreshed within ttl is dropped

	mu   sync.Mutex
	subs map[string]subscriber // return address -> subscriber
}

func New(conn *net.UDPConn, tokens *auth.Tokens) *Server {
	return &Server{conn: conn, tokens: tokens, ttl: protocol.SubscriptionTTL, subs: map[string]subscriber{}}
}

// Serve reads datagrams until the socket is closed, then returns nil. Any
// other read error concerns a single datagram (oversized, ICMP reset on
// Windows after a send to a dead receiver) and is only logged, so one remote
// packet cannot stop the server.
func (s *Server) Serve() error {
	buf := make([]byte, readBuffer)
	for {
		n, addr, err := s.conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			log.Printf("udp: read on %s from %v: %v; datagram dropped", s.conn.LocalAddr(), addr, err)
			continue
		}
		s.handle(buf[:n], addr)
	}
}

func (s *Server) handle(b []byte, addr *net.UDPAddr) {
	var msg protocol.UDPControl
	if len(b) >= protocol.MaxDatagram || json.Unmarshal(b, &msg) != nil {
		log.Printf("udp %s: dropped %d-byte datagram: not a JSON message under %d bytes", addr, len(b), protocol.MaxDatagram)
		return
	}
	key := addr.String()
	switch msg.Type {
	case protocol.TypeSubscribe:
		user, err := s.tokens.Parse(msg.Token)
		if err != nil {
			log.Printf("udp %s: subscribe rejected: %v", addr, err)
			s.reply(addr, protocol.UDPControl{Type: protocol.TypeError, Error: "invalid or expired token"})
			return
		}
		s.mu.Lock()
		_, known := s.subs[key]
		s.subs[key] = subscriber{addr: addr, user: user, expires: time.Now().Add(s.ttl)}
		s.mu.Unlock()
		if !known { // refreshes arrive every few seconds; log only new subscriptions
			log.Printf("udp %s: user %d subscribed", addr, user)
		}
		s.reply(addr, protocol.UDPControl{Type: protocol.TypeSubscribed})
	case protocol.TypeUnsubscribe:
		// Only the subscribed address itself can remove its entry, so no token is needed.
		s.mu.Lock()
		delete(s.subs, key)
		s.mu.Unlock()
		log.Printf("udp %s: unsubscribed", addr)
		s.reply(addr, protocol.UDPControl{Type: protocol.TypeUnsubscribed})
	default:
		log.Printf("udp %s: ignored message type %q", addr, msg.Type)
	}
}

func (s *Server) reply(addr *net.UDPAddr, msg protocol.UDPControl) {
	b, err := json.Marshal(msg)
	if err == nil {
		_, err = s.conn.WriteToUDP(b, addr)
	}
	if err != nil {
		log.Printf("udp %s: reply %s: %v", addr, msg.Type, err)
	}
}

// Broadcast sends ev as one datagram to every live subscriber and returns how
// many sends succeeded. A failed send is logged and skipped: one dead
// receiver never stops the others. A successful send is not a delivery.
func (s *Server) Broadcast(ev protocol.NewChapter) (int, error) {
	ev.Type = protocol.TypeNewChapter
	b, err := json.Marshal(ev)
	if err != nil {
		return 0, fmt.Errorf("encode new_chapter: %w", err)
	}
	if len(b) >= protocol.MaxDatagram {
		return 0, fmt.Errorf("new_chapter for %q is %d bytes, not under %d", ev.MangaID, len(b), protocol.MaxDatagram)
	}
	now := time.Now()
	s.mu.Lock()
	targets := make([]subscriber, 0, len(s.subs))
	for key, sub := range s.subs {
		if now.After(sub.expires) {
			delete(s.subs, key)
			continue
		}
		targets = append(targets, sub)
	}
	s.mu.Unlock()

	sent := 0
	for _, sub := range targets {
		if _, err := s.conn.WriteToUDP(b, sub.addr); err != nil {
			log.Printf("udp %s: send new_chapter to user %d: %v; skipped", sub.addr, sub.user, err)
			continue
		}
		sent++
	}
	return sent, nil
}

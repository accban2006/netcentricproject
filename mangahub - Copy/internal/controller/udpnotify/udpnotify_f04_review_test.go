package udpnotify

import (
	"encoding/json"
	"testing"
	"time"

	"mangahub/internal/model/protocol"
)

// A client that sends its own new_chapter to the server must not get it
// relayed: only the backend's Broadcast (after a catalog update) sends alerts.
func TestReviewClientNewChapterIsNotRelayed(t *testing.T) {
	_, addr := startServer(t, 0)
	victim, forger := dial(t, addr), dial(t, addr)
	victim.subscribe(token(t, 1))
	forger.subscribe(token(t, 2))

	forger.send(protocol.NewChapter{Type: protocol.TypeNewChapter, MangaID: "one-piece", Title: "Fake", Chapter: 9999})
	victim.expectNothing()
	forger.expectNothing()
}

// Unsubscribe is keyed by the sender's address: B leaving must not remove A,
// even when both sockets belong to the same user.
func TestReviewUnsubscribeOnlyRemovesSender(t *testing.T) {
	s, addr := startServer(t, 0)
	a, b := dial(t, addr), dial(t, addr)
	tok := token(t, 7)
	a.subscribe(tok)
	b.subscribe(tok)

	b.send(protocol.UDPControl{Type: protocol.TypeUnsubscribe})
	b.expectType(protocol.TypeUnsubscribed)

	if sent, err := s.Broadcast(release); err != nil || sent != 1 {
		t.Fatalf("Broadcast = %d, %v; want 1 (only A)", sent, err)
	}
	a.expectType(protocol.TypeNewChapter)
	b.expectNothing()
}

// A refresh before the TTL keeps the subscription; without it the entry goes.
func TestReviewRefreshExtendsSubscription(t *testing.T) {
	s, addr := startServer(t, 400*time.Millisecond)
	kept, dropped := dial(t, addr), dial(t, addr)
	kept.subscribe(token(t, 1))
	dropped.subscribe(token(t, 2))

	time.Sleep(250 * time.Millisecond)
	kept.subscribe(token(t, 1)) // refresh
	time.Sleep(250 * time.Millisecond)

	if sent, err := s.Broadcast(release); err != nil || sent != 1 {
		t.Fatalf("Broadcast = %d, %v; want 1 (refreshed subscriber only)", sent, err)
	}
	kept.expectType(protocol.TypeNewChapter)
	dropped.expectNothing()
}

// Many subscribers each get exactly one datagram of the right shape and size.
func TestReviewBroadcastToManySubscribers(t *testing.T) {
	s, addr := startServer(t, 0)
	const n = 50
	clients := make([]client, n)
	for i := range clients {
		clients[i] = dial(t, addr)
		clients[i].subscribe(token(t, int64(i+1)))
	}
	if sent, err := s.Broadcast(release); err != nil || sent != n {
		t.Fatalf("Broadcast = %d, %v; want %d", sent, err, n)
	}
	for i, c := range clients {
		b := c.recv(2 * time.Second)
		var ev protocol.NewChapter
		if b == nil || len(b) >= protocol.MaxDatagram || json.Unmarshal(b, &ev) != nil ||
			ev.Type != protocol.TypeNewChapter || ev.MangaID != "one-piece" || ev.Chapter != 1101 {
			t.Fatalf("client %d got %q", i, b)
		}
		if i == 0 {
			c.expectNothing() // exactly one datagram per subscriber
		}
	}
}

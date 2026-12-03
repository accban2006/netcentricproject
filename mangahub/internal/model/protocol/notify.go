package protocol

import "time"

// UDP chapter notifications: one JSON object per datagram. A client sends
// UDPControl subscribe/unsubscribe from the socket it listens on; the server
// answers with a UDPControl ack or error and later sends NewChapter.
const (
	TypeSubscribe    = "subscribe"
	TypeUnsubscribe  = "unsubscribe"
	TypeSubscribed   = "subscribed"
	TypeUnsubscribed = "unsubscribed"
	TypeNewChapter   = "new_chapter"
	// TypeError is shared with TCP.
)

// SubscriptionTTL is how long the server keeps a subscription that is not
// refreshed. UDP has no disconnect, so a client that quits without
// unsubscribing is forgotten after this; clients refresh every TTL/3, which
// also re-registers them after a server restart.
const SubscriptionTTL = 30 * time.Second

// Every MangaHub datagram is smaller than MaxDatagram, below a typical 1280-byte IPv6
// MTU so a datagram is never fragmented.
const MaxDatagram = 1200

type UDPControl struct {
	Type  string `json:"type"`
	Token string `json:"token,omitempty"`
	Error string `json:"error,omitempty"`
}

type NewChapter struct {
	Type    string `json:"type"`
	MangaID string `json:"manga_id"`
	Title   string `json:"title"`
	Chapter int    `json:"chapter"`
}

package protocol

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// WebSocket discussion: one JSON object per text frame, always with a room.
// The client sends join, leave and chat; the server answers join/leave with
// joined/left (joined is followed by the room's recent history as chat
// messages), relays chat to every member of the room (sender included) with
// From set from the sender's JWT, and reports a rejected message with error.
const (
	TypeJoin   = "join"
	TypeLeave  = "leave"
	TypeJoined = "joined"
	TypeLeft   = "left"
	TypeChat   = "chat"
	// TypeError is shared with TCP and UDP.
)

const (
	DefaultRoom = "general"
	MaxRoomLen  = 32
	MaxChatLen  = 500 // characters of one chat text
)

type ChatMessage struct {
	Type  string `json:"type"`
	Room  string `json:"room,omitempty"`
	Text  string `json:"text,omitempty"`
	From  string `json:"from,omitempty"`  // set by the server; ignored when a client sends it
	At    string `json:"at,omitempty"`    // set by the server: when the chat was saved, RFC 3339 UTC
	Error string `json:"error,omitempty"` // only in type error
}

// ValidRoom accepts 1-32 lowercase letters, digits, '-' or '_', so a room
// name is safe to show and cannot be two spellings of one room.
func ValidRoom(room string) bool {
	if room == "" || len(room) > MaxRoomLen {
		return false
	}
	for _, r := range room {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// ValidChatText accepts 1-500 characters of valid UTF-8 that are not all
// blank. Control characters are refused: a newline or terminal escape in the
// text could draw a fake line that looks like another user's message.
func ValidChatText(text string) bool {
	return strings.TrimSpace(text) != "" && utf8.ValidString(text) && utf8.RuneCountInString(text) <= MaxChatLen &&
		!strings.ContainsFunc(text, unicode.IsControl)
}

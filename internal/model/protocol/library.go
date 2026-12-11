package protocol

// Library statuses accepted by the API and the user_library CHECK constraint.
const (
	StatusPlanToRead = "plan_to_read"
	StatusReading    = "reading"
	StatusCompleted  = "completed"
)

func ValidStatus(s string) bool {
	return s == StatusPlanToRead || s == StatusReading || s == StatusCompleted
}

// LibraryEntry is one row of GET /api/library and the reply of POST
// /api/library and PUT /api/library/:mangaId/progress. Title and
// TotalChapters come from the catalog and are empty when it is unavailable.
type LibraryEntry struct {
	MangaID        string `json:"manga_id"`
	Title          string `json:"title"`
	TotalChapters  int    `json:"total_chapters"`
	Status         string `json:"status"`
	CurrentChapter int    `json:"current_chapter"`
	UpdatedAt      string `json:"updated_at"`
	Version        int    `json:"version"`
}

// TCP progress sync: one JSON object per line. The client's first line must
// be a TCPAuth; the server answers with a TCPAuthResult, then sends
// ProgressUpdated events.
const (
	TypeAuth            = "auth"
	TypeAuthOK          = "auth_ok"
	TypeError           = "error"
	TypeProgressUpdated = "progress_updated"
)

type TCPAuth struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

// TCPAuthResult carries the session ID the client sends back as X-Session-ID,
// so the server can skip the session that made the change.
type TCPAuthResult struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id,omitempty"`
	Error     string `json:"error,omitempty"`
}

type ProgressUpdated struct {
	Type      string `json:"type"`
	MangaID   string `json:"manga_id"`
	Chapter   int    `json:"chapter"`
	Status    string `json:"status"`
	Version   int    `json:"version"`
	UpdatedAt string `json:"updated_at"`
}

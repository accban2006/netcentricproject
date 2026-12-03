package client

import (
	"fmt"
	"time"

	"mangahub/internal/model/protocol"
)

const maxAlerts = 100

// savedAlert is one new_chapter this account received while subscribed.
type savedAlert struct {
	MangaID string    `json:"manga_id"`
	Title   string    `json:"title"`
	Chapter int       `json:"chapter"`
	At      time.Time `json:"at"`
}

// alertFeed holds the Notifications rules: newest first, at most maxAlerts,
// the unread count and the header text. The tview list only renders items.
// It belongs to the UI goroutine.
type alertFeed struct {
	items  []savedAlert
	unread int
	last   string // newest alert, shown next to the unread badge
}

// Load replaces the feed with an account's saved alerts.
func (f *alertFeed) Load(saved []savedAlert) {
	*f = alertFeed{items: saved[:min(len(saved), maxAlerts)]}
}

// Add puts ev first and drops the oldest past the cap. An alert that arrives
// while the Notifications screen is visible is already read.
func (f *alertFeed) Add(ev protocol.NewChapter, at time.Time, onScreen bool) savedAlert {
	title := ev.Title
	if title == "" {
		title = ev.MangaID
	}
	s := savedAlert{MangaID: ev.MangaID, Title: title, Chapter: ev.Chapter, At: at}
	f.items = append([]savedAlert{s}, f.items[:min(len(f.items), maxAlerts-1)]...)
	if !onScreen {
		f.unread++
	}
	f.last = fmt.Sprintf("%s ch %d", title, ev.Chapter)
	return s
}

func (f *alertFeed) MarkRead() { f.unread = 0 }

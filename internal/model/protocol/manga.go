// Package protocol holds the JSON messages shared by the server and the client.
package protocol

// Manga is one catalog entry as returned by GET /api/manga and /api/manga/:id.
// Fields are never omitted, so an empty genre list is [] and not missing.
type Manga struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Author        string   `json:"author"`
	Genres        []string `json:"genres"`
	Status        string   `json:"status"`
	TotalChapters int      `json:"total_chapters"`
	Description   string   `json:"description"`
}

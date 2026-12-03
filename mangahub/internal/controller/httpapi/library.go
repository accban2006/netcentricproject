package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/protocol"
	"mangahub/internal/model/store"
)

// sessionHeader names the TCP session (from its auth ack) that made the
// request; that session already shows the change, so it gets no event.
const sessionHeader = "X-Session-ID"

func libraryHandler(st *store.Store, catalog *catalogclient.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		entries, err := st.Library(c.Request.Context(), auth.UserID(c))
		if err != nil {
			internalError(c, "library", err)
			return
		}
		addCatalogInfo(c.Request.Context(), catalog, entries)
		c.JSON(http.StatusOK, gin.H{"items": entries})
	}
}

// addCatalogInfo fills title and total_chapters. The library is the user's
// own data in backend.db, so it is still served when the catalog is down.
// shortcut: one SearchManga("") reads the whole (small) catalog; add a batch RPC if the catalog grows to thousands of titles.
func addCatalogInfo(ctx context.Context, catalog *catalogclient.Client, entries []protocol.LibraryEntry) {
	if len(entries) == 0 {
		return
	}
	all, err := catalog.Search(ctx, "")
	if err != nil {
		log.Printf("http GET /api/library: catalog info skipped: %v", err)
		return
	}
	byID := make(map[string]protocol.Manga, len(all))
	for _, m := range all {
		byID[m.ID] = m
	}
	for i := range entries {
		if m, ok := byID[entries[i].MangaID]; ok {
			entries[i].Title, entries[i].TotalChapters = m.Title, m.TotalChapters
		}
	}
}

func addToLibraryHandler(st *store.Store, catalog *catalogclient.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in struct {
			MangaID string `json:"manga_id"`
			Status  string `json:"status"`
		}
		if err := c.ShouldBindJSON(&in); err != nil || in.MangaID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "body must be JSON with manga_id and optional status"})
			return
		}
		if in.Status == "" {
			in.Status = protocol.StatusPlanToRead
		}
		if !protocol.ValidStatus(in.Status) {
			badStatus(c)
			return
		}
		m, err := catalog.Get(c.Request.Context(), in.MangaID)
		if err != nil {
			catalogError(c, err)
			return
		}
		e, err := st.AddToLibrary(c.Request.Context(), auth.UserID(c), in.MangaID, in.Status)
		if errors.Is(err, store.ErrAlreadyInLibrary) {
			c.JSON(http.StatusConflict, gin.H{"error": "manga already in your library"})
			return
		}
		if errors.Is(err, store.ErrUnknownUser) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "session expired, sign in again"})
			return
		}
		if err != nil {
			internalError(c, "add to library", err)
			return
		}
		e.Title, e.TotalChapters = m.Title, m.TotalChapters
		c.JSON(http.StatusCreated, e)
	}
}

// updateProgressHandler validates the chapter against the catalog's
// total_chapters, commits it to SQLite, and only then publishes the TCP event.
func updateProgressHandler(st *store.Store, catalog *catalogclient.Client, hub *tcphub.Hub) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in struct {
			CurrentChapter *int   `json:"current_chapter"` // pointer: a missing field is an error, not chapter 0
			Status         string `json:"status"`
		}
		if err := c.ShouldBindJSON(&in); err != nil || in.CurrentChapter == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "body must be JSON with integer current_chapter and optional status"})
			return
		}
		if in.Status != "" && !protocol.ValidStatus(in.Status) {
			badStatus(c)
			return
		}
		mangaID := c.Param("mangaId")
		if !validText(c, mangaID) {
			return
		}
		m, err := catalog.Get(c.Request.Context(), mangaID)
		if err != nil {
			catalogError(c, err)
			return
		}
		chapter, total := *in.CurrentChapter, m.TotalChapters
		if chapter < 0 || chapter > total {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("current_chapter must be between 0 and %d", total)})
			return
		}
		userID := auth.UserID(c)
		e, err := st.UpdateProgress(c.Request.Context(), userID, mangaID, chapter, in.Status)
		if errors.Is(err, store.ErrNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "manga is not in your library"})
			return
		}
		if err != nil {
			internalError(c, "update progress", err)
			return
		}
		n := hub.Publish(userID, c.GetHeader(sessionHeader), protocol.ProgressUpdated{
			MangaID: e.MangaID, Chapter: e.CurrentChapter, Status: e.Status, Version: e.Version, UpdatedAt: e.UpdatedAt,
		})
		log.Printf("http PUT progress: user %d %s chapter %d version %d -> %d other TCP session(s)",
			userID, e.MangaID, e.CurrentChapter, e.Version, n)
		e.Title, e.TotalChapters = m.Title, total
		c.JSON(http.StatusOK, e)
	}
}

func badStatus(c *gin.Context) {
	c.JSON(http.StatusBadRequest, gin.H{"error": "status must be plan_to_read, reading or completed"})
}

package httpapi

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"

	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/udpnotify"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/protocol"
)

const adminHeader = "X-Admin-Token"

// adminOnly runs after the JWT middleware, so a signed-in user without the
// admin token gets 403, not 401. An empty adminToken disables admin routes.
func adminOnly(adminToken string) gin.HandlerFunc {
	return func(c *gin.Context) {
		got := c.GetHeader(adminHeader)
		if adminToken == "" || subtle.ConstantTimeCompare([]byte(got), []byte(adminToken)) != 1 {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "admin access required"})
			return
		}
		c.Next()
	}
}

// releaseHandler raises the manga's total_chapters through gRPC and, only
// after the catalog accepted it, sends new_chapter to the UDP subscribers.
func releaseHandler(catalog *catalogclient.Client, notifier *udpnotify.Server) gin.HandlerFunc {
	return func(c *gin.Context) {
		var in struct {
			Chapter *int `json:"chapter"` // the new total_chapters
		}
		if err := c.ShouldBindJSON(&in); err != nil || in.Chapter == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "body must be JSON with integer chapter (the new total_chapters)"})
			return
		}
		if *in.Chapter < 0 || *in.Chapter > math.MaxInt32 {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("chapter must be between 0 and %d", math.MaxInt32)})
			return
		}
		id := c.Param("id")
		if !validText(c, id) {
			return
		}
		m, err := catalog.UpdateChapters(c.Request.Context(), id, int32(*in.Chapter))
		if errors.Is(err, catalogclient.ErrInvalid) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "chapter must be greater than the manga's current total_chapters"})
			return
		}
		if err != nil {
			catalogError(c, err)
			return
		}
		ev := protocol.NewChapter{MangaID: m.ID, Title: m.Title, Chapter: m.TotalChapters}
		sent, err := notifier.Broadcast(ev)
		if err != nil {
			log.Printf("http POST release: %s: %v", ev.MangaID, err)
		}
		log.Printf("http POST release: admin user %d released %s chapter %d -> sent to %d UDP subscriber(s)",
			auth.UserID(c), ev.MangaID, ev.Chapter, sent)
		// udp_sent counts datagrams handed to the OS; UDP gives no delivery guarantee.
		c.JSON(http.StatusOK, gin.H{"manga": m, "udp_sent": sent})
	}
}

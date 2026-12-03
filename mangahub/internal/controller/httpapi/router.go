// Package httpapi is the Gin REST layer of the server.
package httpapi

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/controller/tcphub"
	"mangahub/internal/controller/udpnotify"
	"mangahub/internal/controller/wshub"
	"mangahub/internal/model/catalogclient"
	"mangahub/internal/model/store"
)

// maxBodyBytes caps every request body; the largest valid one is a small JSON object.
const maxBodyBytes = 64 << 10

// NewRouter builds the Gin engine. Every response, including errors, is JSON.
// Progress updates are published to the other TCP sessions of the user via hub;
// chapter releases are sent to UDP subscribers via notifier; /ws is the chat
// hub. Admin routes need a JWT plus the X-Admin-Token header equal to adminToken.
func NewRouter(catalog *catalogclient.Client, st *store.Store, tokens *auth.Tokens, hub *tcphub.Hub, notifier *udpnotify.Server, chat *wshub.Hub, adminToken string) *gin.Engine {
	r := gin.New()
	r.Use(gin.Logger(), gin.Recovery(), func(c *gin.Context) {
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)
	})
	r.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": "not found"})
	})
	r.GET("/api/health", healthHandler(catalog))
	r.POST("/api/auth/register", registerHandler(st))
	r.POST("/api/auth/login", loginHandler(st, tokens))
	r.GET("/api/manga", searchMangaHandler(catalog))
	r.GET("/api/manga/:id", getMangaHandler(catalog))

	protected := r.Group("/api", tokens.Middleware())
	protected.GET("/library", libraryHandler(st, catalog))
	protected.POST("/library", addToLibraryHandler(st, catalog))
	protected.PUT("/library/:mangaId/progress", updateProgressHandler(st, catalog, hub))

	// The JWT is checked before the upgrade, so a bad token gets a 401 JSON reply, not a WebSocket.
	r.GET("/ws", tokens.Middleware(), func(c *gin.Context) {
		chat.ServeWS(c.Writer, c.Request, auth.UserID(c), auth.Username(c))
	})

	admin := r.Group("/api/admin", tokens.Middleware(), adminOnly(adminToken))
	admin.POST("/manga/:id/release", releaseHandler(catalog, notifier))
	return r
}

// healthHandler always answers 200 because the server itself is alive;
// the catalog state is reported in the body.
func healthHandler(catalog *catalogclient.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		state := "up"
		if err := catalog.Healthy(c.Request.Context()); err != nil {
			state = "unavailable"
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok", "catalog": state})
	}
}

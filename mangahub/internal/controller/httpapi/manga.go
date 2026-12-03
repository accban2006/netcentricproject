package httpapi

import (
	"errors"
	"log"
	"net/http"
	"unicode/utf8"

	"github.com/gin-gonic/gin"

	"mangahub/internal/model/catalogclient"
)

func searchMangaHandler(catalog *catalogclient.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		q := c.Query("q")
		if !validText(c, q) {
			return
		}
		items, err := catalog.Search(c.Request.Context(), q)
		if err != nil {
			catalogError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"items": items})
	}
}

func getMangaHandler(catalog *catalogclient.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		id := c.Param("id")
		if !validText(c, id) {
			return
		}
		m, err := catalog.Get(c.Request.Context(), id)
		if err != nil {
			catalogError(c, err)
			return
		}
		c.JSON(http.StatusOK, m)
	}
}

// validText rejects input that is not valid UTF-8: proto3 strings must be,
// so the gRPC client would fail to marshal it and the reply would be a 500.
func validText(c *gin.Context, s string) bool {
	if utf8.ValidString(s) {
		return true
	}
	c.JSON(http.StatusBadRequest, gin.H{"error": "invalid search query or manga id"})
	return false
}

// catalogError turns a failed catalog call into a JSON error with the mapped
// status; the gRPC detail is logged, not sent to the client.
func catalogError(c *gin.Context, err error) {
	code, msg := http.StatusInternalServerError, "internal server error"
	switch {
	case errors.Is(err, catalogclient.ErrNotFound):
		code, msg = http.StatusNotFound, "manga not found"
	case errors.Is(err, catalogclient.ErrInvalid):
		code, msg = http.StatusBadRequest, "invalid search query or manga id"
	case errors.Is(err, catalogclient.ErrUnavailable):
		code, msg = http.StatusServiceUnavailable, "Catalog service unavailable"
	}
	log.Printf("http %s %s: catalog -> %d: %v", c.Request.Method, c.Request.URL.Path, code, err)
	c.JSON(code, gin.H{"error": msg})
}

package httpapi

import (
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"mangahub/internal/controller/auth"
	"mangahub/internal/model/store"
)

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// bindCredentials parses and validates the JSON body; on failure it has
// already written the 400 response.
func bindCredentials(c *gin.Context) (credentials, bool) {
	var in credentials
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "body must be JSON with username and password"})
		return in, false
	}
	if err := auth.ValidateCredentials(in.Username, in.Password); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return in, false
	}
	return in, true
}

func registerHandler(st *store.Store) gin.HandlerFunc {
	return func(c *gin.Context) {
		in, ok := bindCredentials(c)
		if !ok {
			return
		}
		hash, err := auth.HashPassword(in.Password)
		if err != nil {
			internalError(c, "register", err)
			return
		}
		id, err := st.CreateUser(c.Request.Context(), in.Username, hash)
		if errors.Is(err, store.ErrUsernameTaken) {
			c.JSON(http.StatusConflict, gin.H{"error": "username already taken"})
			return
		}
		if err != nil {
			internalError(c, "register", err)
			return
		}
		c.JSON(http.StatusCreated, gin.H{"id": id, "username": in.Username})
	}
}

func loginHandler(st *store.Store, tokens *auth.Tokens) gin.HandlerFunc {
	return func(c *gin.Context) {
		in, ok := bindCredentials(c)
		if !ok {
			return
		}
		u, err := st.UserByUsername(c.Request.Context(), in.Username)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			internalError(c, "login", err)
			return
		}
		// Unknown user and wrong password get the same answer.
		if !auth.CheckPassword(u.PasswordHash, in.Password) {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid username or password"})
			return
		}
		token, err := tokens.Issue(u.ID, u.Username)
		if err != nil {
			internalError(c, "login", err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"token": token, "user_id": u.ID, "username": u.Username})
	}
}

// internalError logs the cause server-side and returns a generic JSON 500.
func internalError(c *gin.Context, op string, err error) {
	log.Printf("http %s %s: %s: %v", c.Request.Method, c.FullPath(), op, err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "internal server error"})
}

package auth

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/response"
)

// userIDKey is where RequireAuth stores the caller's user id in gin.Context.
const userIDKey = "user_id"

// RequireAuth only lets a request through if it carries a valid access token
// as "Authorization: Bearer <token>". Handlers behind it read the caller with UserID.
func RequireAuth(tokens *TokenManager) gin.HandlerFunc {
	return func(c *gin.Context) {
		scheme, token, ok := strings.Cut(c.GetHeader("Authorization"), " ")
		if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
			response.Error(c, response.Unauthorized("Missing bearer token"))
			return
		}
		userID, err := tokens.parseUserID(token, TokenAccess)
		if err != nil {
			response.Error(c, &response.AppError{
				Status:  http.StatusUnauthorized,
				Message: "Invalid or expired access token",
				Err:     err,
			})
			return
		}
		c.Set(userIDKey, userID)
		c.Next()
	}
}

// UserID returns the id of the user making the request. Only valid behind RequireAuth.
func UserID(c *gin.Context) int64 {
	return c.GetInt64(userIDKey)
}

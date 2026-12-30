package httpapi

import (
	"strings"

	"github.com/gin-gonic/gin"

	"server/internal/auth"
)

const identityKey = "identity"

// requireAuth only lets signed-in users through. Handlers after it can call
// identity to see who they are.
func (a *api) requireAuth(c *gin.Context) {
	id, err := a.Auth.Authenticate(c.Request.Context(), accessToken(c))
	if err != nil {
		failWith(c, err)
		return
	}
	c.Set(identityKey, id)
}

// identity returns the user behind a request that passed requireAuth.
func identity(c *gin.Context) auth.Identity {
	return c.MustGet(identityKey).(auth.Identity)
}

// accessToken returns the token from the Authorization header, which apps use,
// or from the cookie, which browsers use.
func accessToken(c *gin.Context) string {
	if header := c.GetHeader("Authorization"); header != "" {
		scheme, token, _ := strings.Cut(header, " ")
		if strings.EqualFold(scheme, "Bearer") {
			return token
		}
		return ""
	}
	token, _ := c.Cookie(accessCookie)
	return token
}

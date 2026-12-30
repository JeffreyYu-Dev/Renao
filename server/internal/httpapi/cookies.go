package httpapi

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"server/internal/auth"
)

const (
	accessCookie  = "access_token"
	refreshCookie = "refresh_token"
	loginCookie   = "login"

	// authPath keeps a cookie away from the routes that don't need it.
	authPath = "/auth"
)

func (a *api) setTokenCookies(c *gin.Context, tokens auth.Tokens) {
	a.setCookie(c, accessCookie, tokens.Access, "/", auth.AccessTokenTTL)
	a.setCookie(c, refreshCookie, tokens.Refresh, authPath, auth.RefreshTokenTTL)
}

func (a *api) clearTokenCookies(c *gin.Context) {
	a.clearCookie(c, accessCookie, "/")
	a.clearCookie(c, refreshCookie, authPath)
}

func (a *api) setCookie(c *gin.Context, name, value, path string, ttl time.Duration) {
	a.writeCookie(c, name, value, path, int(ttl.Seconds()))
}

func (a *api) clearCookie(c *gin.Context, name, path string) {
	a.writeCookie(c, name, "", path, -1)
}

func (a *api) writeCookie(c *gin.Context, name, value, path string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   maxAge,
		Secure:   a.PublicURL.Scheme == "https",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

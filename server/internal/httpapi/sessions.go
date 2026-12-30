package httpapi

import (
	"errors"
	"io"
	"net/http"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/auth"
)

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"` // seconds
	RefreshToken string `json:"refresh_token"`
}

func sendTokens(c *gin.Context, tokens auth.Tokens) {
	c.JSON(http.StatusOK, tokenResponse{
		AccessToken:  tokens.Access,
		TokenType:    "Bearer",
		ExpiresIn:    int(auth.AccessTokenTTL.Seconds()),
		RefreshToken: tokens.Refresh,
	})
}

// redeemCode swaps an app's login code for tokens.
func (a *api) redeemCode(c *gin.Context) {
	var body struct {
		Code         string `json:"code" binding:"required"`
		CodeVerifier string `json:"code_verifier" binding:"required"`
		DeviceName   string `json:"device_name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "code and code_verifier are required")
		return
	}
	tokens, err := a.Auth.RedeemLoginCode(c.Request.Context(), body.Code, body.CodeVerifier, body.DeviceName)
	if err != nil {
		failWith(c, err)
		return
	}
	sendTokens(c, tokens)
}

// refresh replaces a device's tokens. Browsers send theirs in a cookie and get
// new cookies. Apps send theirs in the body and get new ones in the reply.
func (a *api) refresh(c *gin.Context) {
	token, fromCookie, ok := refreshToken(c)
	if !ok {
		return
	}
	tokens, err := a.Auth.Refresh(c.Request.Context(), token)
	if err != nil {
		if fromCookie && errors.Is(err, auth.ErrInvalidToken) {
			a.clearTokenCookies(c)
		}
		failWith(c, err)
		return
	}
	if fromCookie {
		a.setTokenCookies(c, tokens)
		c.Status(http.StatusNoContent)
		return
	}
	sendTokens(c, tokens)
}

// logout signs this device out. It takes the refresh token, so it works even
// when the access token has expired.
func (a *api) logout(c *gin.Context) {
	token, fromCookie, ok := refreshToken(c)
	if !ok {
		return
	}
	if err := a.Auth.SignOut(c.Request.Context(), token); err != nil {
		failWith(c, err)
		return
	}
	if fromCookie {
		a.clearTokenCookies(c)
	}
	c.Status(http.StatusNoContent)
}

// refreshToken returns the token in the body, or else the one in the cookie. If
// there is neither, it ends the request.
func refreshToken(c *gin.Context) (token string, fromCookie, ok bool) {
	var body struct {
		RefreshToken string `json:"refresh_token"`
	}
	if err := c.ShouldBindJSON(&body); err != nil && !errors.Is(err, io.EOF) {
		fail(c, http.StatusBadRequest, "the body must be JSON")
		return "", false, false
	}
	if body.RefreshToken != "" {
		return body.RefreshToken, false, true
	}
	if token, _ := c.Cookie(refreshCookie); token != "" {
		return token, true, true
	}
	fail(c, http.StatusUnauthorized, "not signed in")
	return "", false, false
}

func (a *api) logoutAll(c *gin.Context) {
	if err := a.Auth.SignOutAll(c.Request.Context(), identity(c).User.ID); err != nil {
		failWith(c, err)
		return
	}
	a.clearTokenCookies(c)
	c.Status(http.StatusNoContent)
}

func (a *api) me(c *gin.Context) {
	c.JSON(http.StatusOK, identity(c).User)
}

func (a *api) listSessions(c *gin.Context) {
	type session struct {
		auth.Session
		Current bool `json:"current"`
	}
	id := identity(c)
	sessions, err := a.Auth.Sessions(c.Request.Context(), id.User.ID)
	if err != nil {
		failWith(c, err)
		return
	}
	list := make([]session, len(sessions))
	for i, s := range sessions {
		list[i] = session{Session: s, Current: s.ID == id.SessionID}
	}
	c.JSON(http.StatusOK, gin.H{"sessions": list})
}

func (a *api) endSession(c *gin.Context) {
	sessionID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		failWith(c, auth.ErrNotFound)
		return
	}
	if err := a.Auth.EndSession(c.Request.Context(), identity(c).User.ID, sessionID); err != nil {
		failWith(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

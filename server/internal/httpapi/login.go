package httpapi

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/oauth2"

	"server/internal/auth"
)

const (
	// loginTTL is how long someone has to finish signing in with a provider.
	loginTTL        = 10 * time.Minute
	providerTimeout = 10 * time.Second
	// challengeLength is the length of every PKCE S256 challenge.
	challengeLength = 43
)

// startLogin sends the browser to the provider. Apps add these to the URL:
//
//	client          desktop or mobile
//	redirect_uri    where the app waits for its login code
//	state           sent back with the code, so the app knows it's the right one
//	code_challenge  a PKCE S256 challenge
func (a *api) startLogin(c *gin.Context) {
	name := c.Param("provider")
	provider, ok := a.Providers[name]
	if !ok {
		fail(c, http.StatusNotFound, "unknown sign-in provider")
		return
	}

	login := auth.Login{
		Provider: name,
		State:    rand.Text(),
		Verifier: oauth2.GenerateVerifier(),
		Device:   auth.DeviceType(c.DefaultQuery("client", string(auth.Web))),
	}
	switch login.Device {
	case auth.Web:
	case auth.Desktop, auth.Mobile:
		login.RedirectURI = c.Query("redirect_uri")
		login.AppState = c.Query("state")
		login.CodeChallenge = c.Query("code_challenge")
		if !a.validRedirect(login.Device, login.RedirectURI) {
			fail(c, http.StatusBadRequest, "redirect_uri is not allowed")
			return
		}
		if login.AppState == "" || len(login.CodeChallenge) != challengeLength {
			fail(c, http.StatusBadRequest, "state and an S256 code_challenge are required")
			return
		}
	default:
		fail(c, http.StatusBadRequest, "client must be web, desktop or mobile")
		return
	}

	token, err := a.Signer.SignLogin(login, loginTTL)
	if err != nil {
		failWith(c, err)
		return
	}
	a.setCookie(c, loginCookie, token, authPath, loginTTL)
	c.Redirect(http.StatusFound, a.oauth(name, provider).AuthCodeURL(login.State,
		oauth2.S256ChallengeOption(login.Verifier),
		// Signing out here doesn't sign people out of the provider. Without this,
		// it would sign them back in to the same account without asking.
		oauth2.SetAuthURLParam("prompt", "select_account"),
	))
}

// finishLogin is where the provider sends the browser back to.
func (a *api) finishLogin(c *gin.Context) {
	name := c.Param("provider")
	cookie, _ := c.Cookie(loginCookie)
	a.clearCookie(c, loginCookie, authPath)

	login, err := a.Signer.ParseLogin(cookie)
	if err != nil || login.Provider != name ||
		subtle.ConstantTimeCompare([]byte(login.State), []byte(c.Query("state"))) != 1 {
		fail(c, http.StatusBadRequest, "this sign-in has expired, please try again")
		return
	}
	provider, ok := a.Providers[name]
	if !ok {
		fail(c, http.StatusNotFound, "unknown sign-in provider")
		return
	}
	code := c.Query("code")
	if code == "" {
		failLogin(c, login, http.StatusBadRequest, "access_denied", "sign-in was cancelled")
		return
	}

	profile, err := a.profile(c.Request.Context(), name, provider, code, login.Verifier)
	if err != nil {
		slog.ErrorContext(c.Request.Context(), "read profile", "provider", name, "err", err)
		failLogin(c, login, http.StatusBadGateway, "server_error", "could not sign in with "+name)
		return
	}
	userID, err := a.Auth.SignIn(c.Request.Context(), profile)
	if errors.Is(err, auth.ErrUnverifiedEmail) {
		failLogin(c, login, http.StatusForbidden, "unverified_email", "verify your email with "+name+" first")
		return
	}
	if err != nil {
		slog.ErrorContext(c.Request.Context(), "sign in", "err", err)
		failLogin(c, login, http.StatusInternalServerError, "server_error", "something went wrong")
		return
	}

	if login.RedirectURI != "" {
		code, err := a.Auth.CreateLoginCode(c.Request.Context(), userID, login.Device, login.CodeChallenge)
		if err != nil {
			slog.ErrorContext(c.Request.Context(), "create login code", "err", err)
			failLogin(c, login, http.StatusInternalServerError, "server_error", "something went wrong")
			return
		}
		redirectToApp(c, login, "code", code)
		return
	}

	tokens, err := a.Auth.StartSession(c.Request.Context(), userID, auth.Web, browserName(c.Request.UserAgent()))
	if err != nil {
		failWith(c, err)
		return
	}
	a.setTokenCookies(c, tokens)
	c.Redirect(http.StatusSeeOther, a.WebURL.String())
}

func (a *api) profile(ctx context.Context, name string, provider auth.Provider, code, verifier string) (auth.Profile, error) {
	ctx, cancel := context.WithTimeout(ctx, providerTimeout)
	defer cancel()
	config := a.oauth(name, provider)
	token, err := config.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		return auth.Profile{}, err
	}
	return provider.Profile(ctx, config.Client(ctx, token))
}

func (a *api) oauth(name string, provider auth.Provider) *oauth2.Config {
	config := provider.OAuth
	config.RedirectURL = a.PublicURL.JoinPath("auth", name, "callback").String()
	return &config
}

// validRedirect reports whether a login code may be sent to uri. Codes must only
// reach the app that asked: on a desktop, one that listens on this computer.
func (a *api) validRedirect(device auth.DeviceType, uri string) bool {
	if device == auth.Mobile {
		return uri != "" && uri == a.MobileRedirectURI
	}
	u, err := url.Parse(uri)
	return err == nil &&
		u.Scheme == "http" &&
		(u.Hostname() == "127.0.0.1" || u.Hostname() == "::1") &&
		u.Port() != "" &&
		u.Path == "/callback" &&
		u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// failLogin tells whoever started the sign-in that it didn't work.
func failLogin(c *gin.Context, login auth.Login, status int, code, message string) {
	if login.RedirectURI != "" {
		redirectToApp(c, login, "error", code)
		return
	}
	fail(c, status, message)
}

func redirectToApp(c *gin.Context, login auth.Login, key, value string) {
	u, err := url.Parse(login.RedirectURI)
	if err != nil {
		failWith(c, err)
		return
	}
	u.RawQuery = url.Values{key: {value}, "state": {login.AppState}}.Encode()
	c.Redirect(http.StatusFound, u.String())
}

// browserName turns a User-Agent into a name for the device list, such as
// "Chrome on macOS". The order matters: Edge also says Chrome, and Chrome also
// says Safari.
func browserName(userAgent string) string {
	find := func(names [][2]string) string {
		for _, n := range names {
			if strings.Contains(userAgent, n[0]) {
				return n[1]
			}
		}
		return ""
	}
	browser := find([][2]string{
		{"Edg", "Edge"}, {"Firefox/", "Firefox"}, {"FxiOS/", "Firefox"},
		{"Chrome/", "Chrome"}, {"CriOS/", "Chrome"}, {"Safari/", "Safari"},
	})
	system := find([][2]string{
		{"iPhone", "iPhone"}, {"iPad", "iPad"}, {"Android", "Android"},
		{"Windows", "Windows"}, {"Mac OS X", "macOS"}, {"Linux", "Linux"},
	})
	switch {
	case browser == "":
		return "Web browser"
	case system == "":
		return browser
	default:
		return browser + " on " + system
	}
}

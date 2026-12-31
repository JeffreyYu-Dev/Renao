// Package httpapi serves the server's HTTP API.
package httpapi

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"

	"server/internal/auth"
	"server/internal/files"
	"server/internal/libraries"
)

const (
	maxBodySize = 16 << 10
	picturePath = "/me/picture"
)

// Options are what the API needs to run.
type Options struct {
	Auth      *auth.Service
	Libraries *libraries.Service
	Files     *files.Service
	Signer    *auth.Signer
	Providers map[string]auth.Provider

	// PublicURL is where browsers reach this API. WebURL is where they go after
	// signing in on the web.
	PublicURL, WebURL *url.URL
	// MobileRedirectURI is where the phone app gets its login code. Empty turns
	// phone sign-in off.
	MobileRedirectURI string
	// SignOfLife is how often GET /events shows that it's still there, and checks that the
	// device is still signed in. A minute if it's 0.
	SignOfLife time.Duration
}

type api struct {
	Options
}

// New returns the API's handler.
func New(opts Options) (http.Handler, error) {
	a := &api{Options: opts}
	a.SignOfLife = cmp.Or(a.SignOfLife, time.Minute)

	r := gin.New()
	// Don't believe X-Forwarded-For from just anyone.
	if err := r.SetTrustedProxies(nil); err != nil {
		return nil, err
	}
	// Query strings hold login codes, so they stay out of the log.
	r.Use(gin.LoggerWithConfig(gin.LoggerConfig{SkipQueryString: true}), gin.Recovery(), limitBody)

	r.GET("/healthz", func(c *gin.Context) { c.Status(http.StatusNoContent) })

	public := r.Group("/auth", noStore)
	public.GET("/:provider", a.startLogin)
	public.GET("/:provider/callback", a.finishLogin)
	public.POST("/token", a.redeemCode)
	public.POST("/refresh", a.refresh)
	public.POST("/logout", a.logout)

	// Pictures are for everyone who sees the person, and their ids can't be guessed.
	r.GET("/pictures/:id", a.picture)

	// Everything in this group needs a signed-in user. Add new routes here.
	protected := r.Group("", noStore, a.requireAuth)
	protected.GET("/me", a.me)
	protected.PATCH("/me", a.changeMe)
	protected.PUT(picturePath, a.setPicture)
	protected.DELETE(picturePath, a.removePicture)
	protected.GET("/me/storage", a.storage)
	protected.GET("/sessions", a.listSessions)
	protected.DELETE("/sessions/:id", a.endSession)
	protected.POST("/auth/logout-all", a.logoutAll)
	protected.GET("/libraries", a.listLibraries)
	protected.POST("/libraries", a.makeLibrary)
	protected.PATCH("/libraries/:id", a.renameLibrary)
	protected.GET("/libraries/:id/key", a.libraryKey)

	protected.GET("/files/:id/versions", a.fileHistory)
	protected.GET("/libraries/:id/deleted", a.deletedFiles)
	protected.POST("/files/:id/restore", a.restoreFile)
	protected.PATCH("/versions/:id", a.labelVersion)

	protected.GET("/events", a.events)

	// These may be large and slow. A new one has to be in fileRoutes too.
	slow := protected.Group("", takeTime)
	slow.POST("/libraries/:id/uploads", a.startUpload)
	slow.POST("/libraries/:id/changes", a.applyChanges)
	slow.GET("/uploads/:id", a.missingChunks)
	slow.POST("/uploads/:id/links", a.uploadLinks)
	slow.POST("/uploads/:id/stored", a.storedChunks)
	slow.POST("/uploads/:id/finish", a.finishUpload)
	slow.GET("/libraries/:id/changes", a.listChanges)
	slow.POST("/libraries/:id/versions", a.versionChunks)
	slow.POST("/libraries/:id/links", a.downloadLinks)
	slow.POST("/libraries/:id/settle", a.settleFiles)

	// Cookies are sent by the browser on its own, so other sites mustn't be able
	// to make it send requests that change something.
	csrf := http.NewCrossOriginProtection()
	webOrigin := opts.WebURL.Scheme + "://" + opts.WebURL.Host
	if err := csrf.AddTrustedOrigin(webOrigin); err != nil {
		return nil, fmt.Errorf("trust %s: %w", webOrigin, err)
	}
	return csrf.Handler(r), nil
}

func limitBody(c *gin.Context) {
	var limit int64 = maxBodySize
	switch {
	case c.FullPath() == picturePath:
		limit = auth.MaxPictureSize
	case fileRoutes[c.FullPath()]:
		limit = maxFilesBody
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
}

func noStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
}

// fail ends the request with an error the caller can read.
func fail(c *gin.Context, status int, message string) {
	c.AbortWithStatusJSON(status, gin.H{"error": message})
}

// failWith picks the response for err. Unexpected errors are logged, and their
// details kept from the caller.
func failWith(c *gin.Context, err error) {
	if full, ok := errors.AsType[*files.StorageFullError](err); ok {
		c.AbortWithStatusJSON(http.StatusInsufficientStorage, gin.H{"error": "the storage is full", "missing_bytes": full.Missing})
		return
	}
	switch {
	case errors.Is(err, auth.ErrInvalidToken):
		fail(c, http.StatusUnauthorized, "invalid or expired token")
	case errors.Is(err, auth.ErrNotFound), errors.Is(err, libraries.ErrNotFound), errors.Is(err, files.ErrNotFound):
		fail(c, http.StatusNotFound, "not found")
	case errors.Is(err, auth.ErrInvalidName):
		fail(c, http.StatusBadRequest, "a name needs 1 to 100 characters")
	case errors.Is(err, libraries.ErrInvalidName):
		fail(c, http.StatusBadRequest, "a library's name needs 1 to 255 characters")
	case errors.Is(err, libraries.ErrInvalidID):
		fail(c, http.StatusBadRequest, "a library needs an id")
	case errors.Is(err, files.ErrInvalid):
		fail(c, http.StatusBadRequest, "the request isn't valid")
	case errors.Is(err, auth.ErrInvalidPicture):
		fail(c, http.StatusBadRequest, "a picture has to be PNG or JPEG, up to 1 MB and 1024 × 1024")
	default:
		slog.ErrorContext(c.Request.Context(), "request failed", "path", c.FullPath(), "err", err)
		fail(c, http.StatusInternalServerError, "something went wrong")
	}
}

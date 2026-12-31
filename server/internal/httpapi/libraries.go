package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/keys"
	"server/internal/libraries"
)

func (a *api) listLibraries(c *gin.Context) {
	list, err := a.Libraries.List(c.Request.Context(), identity(c).User.ID)
	if err != nil {
		failWith(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"libraries": list})
}

// makeLibrary gets the id from the daemon, so trying again can't make two. The
// daemon also says who it's for, because somebody else may have signed in since.
func (a *api) makeLibrary(c *gin.Context) {
	var body struct {
		ID     uuid.UUID `json:"id"`
		UserID uuid.UUID `json:"user_id"`
		Name   string    `json:"name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || body.UserID == uuid.Nil() {
		fail(c, http.StatusBadRequest, "the body must be JSON with an id, a user_id and a name")
		return
	}
	user := identity(c).User.ID
	if body.UserID != user {
		fail(c, http.StatusConflict, "somebody else is signed in")
		return
	}
	library, err := a.Libraries.Make(c.Request.Context(), user, body.ID, body.Name)
	sendLibrary(c, library, err)
}

func (a *api) renameLibrary(c *gin.Context) {
	id, ok := libraryID(c)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "the body must be JSON with a name")
		return
	}
	library, err := a.Libraries.Rename(c.Request.Context(), identity(c).User.ID, id, body.Name)
	sendLibrary(c, library, err)
}

func (a *api) libraryKey(c *gin.Context) {
	id, ok := libraryID(c)
	if !ok {
		return
	}
	key, err := a.Libraries.Key(c.Request.Context(), identity(c).User.ID, id)
	if errors.Is(err, keys.ErrCantOpen) {
		slog.ErrorContext(c.Request.Context(), "a library's key doesn't open, so nobody can read its files", "library", id)
		fail(c, http.StatusInternalServerError, "something went wrong")
		return
	}
	if err != nil {
		failWith(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"key": key})
}

// libraryID returns the id in the path. If it isn't one, it ends the request.
func libraryID(c *gin.Context) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		failWith(c, libraries.ErrNotFound)
		return uuid.UUID{}, false
	}
	return id, true
}

func sendLibrary(c *gin.Context, library libraries.Library, err error) {
	if err != nil {
		failWith(c, err)
		return
	}
	c.JSON(http.StatusOK, library)
}

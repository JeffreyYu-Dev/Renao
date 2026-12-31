package httpapi

import (
	"cmp"
	"net/http"
	"strconv"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/files"
)

func (a *api) fileHistory(c *gin.Context) {
	file, before, ok := idAndBefore(c)
	if !ok {
		return
	}
	history, err := a.Files.History(c.Request.Context(), identity(c).User.ID, file, int(min(before, 1<<31-1)))
	send(c, history, err)
}

func (a *api) deletedFiles(c *gin.Context) {
	library, before, ok := idAndBefore(c)
	if !ok {
		return
	}
	list, err := a.Files.Deleted(c.Request.Context(), identity(c).User.ID, library, before)
	send(c, gin.H{"files": list}, err)
}

func (a *api) restoreFile(c *gin.Context) {
	var body struct {
		VersionID uuid.UUID `json:"version_id"` // the newest if there's none
	}
	file, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	outcome, err := a.Files.Restore(c.Request.Context(), author(c), file, body.VersionID)
	send(c, outcome, err)
}

func (a *api) labelVersion(c *gin.Context) {
	var body struct {
		Title *string `json:"title"`
		Tag   *string `json:"tag"`
	}
	version, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	if err := a.Files.Label(c.Request.Context(), identity(c).User.ID, version, body.Title, body.Tag); err != nil {
		failWith(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// idAndBefore is for lists that go back: before is the number of the last one that's known, or 0.
func idAndBefore(c *gin.Context) (id uuid.UUID, before int64, ok bool) {
	if id, ok = idAndBody(c, nil); !ok {
		return id, 0, false
	}
	before, err := strconv.ParseInt(cmp.Or(c.Query("before"), "0"), 10, 64)
	if err != nil {
		failWith(c, files.ErrInvalid)
		return id, 0, false
	}
	return id, before, true
}

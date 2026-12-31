package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/files"
)

const (
	// A large file is a long list of chunks, and it takes a while to save.
	maxFilesBody    = 8 << 20
	maxFilesRequest = 2 * time.Minute
)

// fileRoutes are the routes that may have a large body and take long.
var fileRoutes = map[string]bool{
	"/libraries/:id/uploads":  true,
	"/libraries/:id/changes":  true,
	"/libraries/:id/versions": true,
	"/libraries/:id/links":    true,
	"/libraries/:id/settle":   true,
	"/uploads/:id":            true,
	"/uploads/:id/links":      true,
	"/uploads/:id/stored":     true,
	"/uploads/:id/finish":     true,
}

// takeTime gives a request more time than others have. Only for people who are signed in.
func takeTime(c *gin.Context) {
	control, until := http.NewResponseController(c.Writer), time.Now().Add(maxFilesRequest)
	if err := errors.Join(control.SetReadDeadline(until), control.SetWriteDeadline(until)); err != nil {
		failWith(c, err)
	}
}

func (a *api) storage(c *gin.Context) {
	stored, err := a.Files.Storage(c.Request.Context(), identity(c).User.ID)
	send(c, stored, err)
}

func (a *api) startUpload(c *gin.Context) {
	var upload files.Upload
	library, ok := idAndBody(c, &upload)
	if !ok {
		return
	}
	missing, err := a.Files.Start(c.Request.Context(), identity(c).User.ID, library, upload)
	send(c, gin.H{"missing": missing}, err)
}

func (a *api) missingChunks(c *gin.Context) {
	upload, ok := idAndBody(c, nil)
	if !ok {
		return
	}
	missing, err := a.Files.Missing(c.Request.Context(), identity(c).User.ID, upload)
	send(c, gin.H{"missing": missing}, err)
}

func (a *api) uploadLinks(c *gin.Context) {
	var body struct {
		Chunks []files.Sealed `json:"chunks"`
	}
	upload, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	links, err := a.Files.Links(c.Request.Context(), identity(c).User.ID, upload, body.Chunks)
	send(c, gin.H{"links": links}, err)
}

func (a *api) storedChunks(c *gin.Context) {
	var body struct {
		Chunks []int `json:"chunks"`
	}
	upload, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	missing, err := a.Files.Stored(c.Request.Context(), identity(c).User.ID, upload, body.Chunks)
	send(c, gin.H{"missing": missing}, err)
}

func (a *api) finishUpload(c *gin.Context) {
	upload, ok := idAndBody(c, nil)
	if !ok {
		return
	}
	finished, err := a.Files.Finish(c.Request.Context(), author(c), upload)
	send(c, finished, err)
}

func (a *api) applyChanges(c *gin.Context) {
	var body struct {
		Changes []files.Change `json:"changes"`
	}
	library, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	results, err := a.Files.Apply(c.Request.Context(), author(c), library, body.Changes)
	send(c, gin.H{"results": results}, err)
}

func (a *api) settleFiles(c *gin.Context) {
	var body struct {
		Files []files.Settling `json:"files"`
	}
	library, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	results, err := a.Files.Settle(c.Request.Context(), author(c), library, body.Files)
	send(c, gin.H{"results": results}, err)
}

func (a *api) listChanges(c *gin.Context) {
	library, ok := idAndBody(c, nil)
	if !ok {
		return
	}
	after, err := strconv.ParseInt(c.Query("after"), 10, 64)
	if err != nil {
		failWith(c, files.ErrInvalid)
		return
	}
	list, err := a.Files.Changes(c.Request.Context(), identity(c).User.ID, library, after)
	send(c, gin.H{"files": list}, err)
}

func (a *api) versionChunks(c *gin.Context) {
	var body struct {
		Versions []uuid.UUID `json:"versions"`
	}
	library, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	lists, err := a.Files.Versions(c.Request.Context(), identity(c).User.ID, library, body.Versions)
	send(c, gin.H{"versions": lists}, err)
}

func (a *api) downloadLinks(c *gin.Context) {
	var body struct {
		Chunks [][]byte `json:"chunks"`
	}
	library, ok := idAndBody(c, &body)
	if !ok {
		return
	}
	links, err := a.Files.Downloads(c.Request.Context(), identity(c).User.ID, library, body.Chunks)
	send(c, gin.H{"links": links}, err)
}

func author(c *gin.Context) files.Author {
	id := identity(c)
	return files.Author{User: id.User.ID, Device: id.Device}
}

// idAndBody returns the id in the path, and reads the body unless it's nil. If either is
// wrong, it ends the request.
func idAndBody(c *gin.Context, body any) (id uuid.UUID, ok bool) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		failWith(c, files.ErrNotFound)
		return id, false
	}
	if body == nil {
		return id, true
	}
	err = c.ShouldBindJSON(body)
	if _, large := errors.AsType[*http.MaxBytesError](err); large {
		fail(c, http.StatusRequestEntityTooLarge, "the body is too large")
		return id, false
	}
	if err != nil {
		failWith(c, files.ErrInvalid)
		return id, false
	}
	return id, true
}

func send(c *gin.Context, reply any, err error) {
	if err != nil {
		failWith(c, err)
		return
	}
	c.JSON(http.StatusOK, reply)
}

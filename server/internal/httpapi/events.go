package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/files"
)

const (
	maxWatched = 1000             // libraries
	eventTime  = 30 * time.Second // for one line to be sent
)

// events stays open, and sends a line of JSON whenever a library has a new number. An empty
// line now and then shows that it's still there. It ends when the device is signed out.
func (a *api) events(c *gin.Context) {
	var libraries []uuid.UUID
	for _, text := range c.QueryArray("library") {
		id, err := uuid.Parse(text)
		if err != nil {
			failWith(c, files.ErrInvalid)
			return
		}
		libraries = append(libraries, id)
	}
	if len(libraries) == 0 || len(libraries) > maxWatched {
		failWith(c, files.ErrInvalid)
		return
	}
	ctx, who := c.Request.Context(), identity(c)
	news, err := a.Files.Watch(ctx, who.User.ID, libraries)
	if err != nil {
		failWith(c, err)
		return
	}
	control := http.NewResponseController(c.Writer)
	write := func(line []byte) bool {
		if err := control.SetWriteDeadline(time.Now().Add(eventTime)); err != nil {
			return false
		}
		_, err := c.Writer.Write(append(line, '\n'))
		return errors.Join(err, control.Flush()) == nil
	}
	if err := control.SetReadDeadline(time.Time{}); err != nil {
		failWith(c, err)
		return
	}
	c.Header("Content-Type", "application/x-ndjson")
	c.Status(http.StatusOK)

	life := time.NewTicker(a.SignOfLife)
	defer life.Stop()
	for {
		var line []byte
		select {
		case one, ok := <-news:
			if !ok {
				return
			}
			line, _ = json.Marshal(one) // ids and numbers always work
		case <-life.C:
			// By session, because the token itself ends long before.
			signedIn, err := a.Auth.SignedIn(ctx, who.SessionID)
			if err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "is a device still signed in", "err", err)
			}
			if err != nil || !signedIn {
				return
			}
		}
		if !write(line) {
			return
		}
	}
}

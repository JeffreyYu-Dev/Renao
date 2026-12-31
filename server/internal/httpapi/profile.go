package httpapi

import (
	"errors"
	"io"
	"net/http"
	"uuid"

	"github.com/gin-gonic/gin"

	"server/internal/auth"
)

func (a *api) me(c *gin.Context) {
	a.sendUser(c, identity(c).User)
}

func (a *api) sendUser(c *gin.Context, user auth.User) {
	if user.PictureID != nil {
		user.AvatarURL = a.PublicURL.JoinPath("pictures", user.PictureID.String()).String()
	}
	c.JSON(http.StatusOK, user)
}

func (a *api) changeMe(c *gin.Context) {
	var body struct {
		Name string `json:"name"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		fail(c, http.StatusBadRequest, "the body must be JSON with a name")
		return
	}
	a.sendChanged(c, a.Auth.SetName(c.Request.Context(), identity(c).User.ID, body.Name))
}

func (a *api) setPicture(c *gin.Context) {
	picture, err := io.ReadAll(c.Request.Body)
	if tooLarge := new(http.MaxBytesError); errors.As(err, &tooLarge) {
		failWith(c, auth.ErrInvalidPicture)
		return
	}
	if err != nil {
		fail(c, http.StatusBadRequest, "the picture didn't arrive")
		return
	}
	a.sendChanged(c, a.Auth.SetPicture(c.Request.Context(), identity(c).User.ID, picture))
}

func (a *api) removePicture(c *gin.Context) {
	a.sendChanged(c, a.Auth.RemovePicture(c.Request.Context(), identity(c).User.ID))
}

// sendChanged replies with the user as they are after a change, unless it failed.
func (a *api) sendChanged(c *gin.Context, err error) {
	if err != nil {
		failWith(c, err)
		return
	}
	user, err := a.Auth.User(c.Request.Context(), identity(c).User.ID)
	if err != nil {
		failWith(c, err)
		return
	}
	a.sendUser(c, user)
}

func (a *api) picture(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		failWith(c, auth.ErrNotFound)
		return
	}
	picture, err := a.Auth.Picture(c.Request.Context(), id)
	if err != nil {
		failWith(c, err)
		return
	}
	// A new picture gets a new id, so this one never changes.
	c.Header("Cache-Control", "public, max-age=31536000, immutable")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, picture.Type, picture.Image)
}

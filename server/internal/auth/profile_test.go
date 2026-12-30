package auth

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
	"uuid"
)

// user returns the user as a signed-in device sees them.
func (ts *testService) user(t *testing.T, id uuid.UUID) User {
	t.Helper()
	identity, err := ts.Authenticate(t.Context(), ts.start(t, id, "Mac").Access)
	if err != nil {
		t.Fatal(err)
	}
	return identity.User
}

func testPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestSignInKeepsOwnProfile(t *testing.T) {
	ts := newTestService(t)
	provided := ada
	provided.AvatarURL = "https://example.com/1.png"
	id := ts.signIn(t, provided)
	if u := ts.user(t, id); u.Name != "Ada" || u.AvatarURL != provided.AvatarURL || u.OwnPicture || u.PictureID != nil {
		t.Errorf("provided: %+v", u)
	}

	if err := ts.SetName(t.Context(), id, "  Countess Ada "); err != nil {
		t.Fatal(err)
	}
	provided.AvatarURL = "https://example.com/2.png"
	ts.signIn(t, provided)
	if u := ts.user(t, id); u.Name != "Countess Ada" || u.AvatarURL != provided.AvatarURL {
		t.Errorf("own name: %+v", u)
	}

	if err := ts.SetPicture(t.Context(), id, testPNG(t, 8, 8)); err != nil {
		t.Fatal(err)
	}
	ts.signIn(t, provided)
	if u := ts.user(t, id); u.PictureID == nil || u.AvatarURL != "" || !u.OwnPicture {
		t.Errorf("own picture: %+v", u)
	}

	if err := ts.RemovePicture(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	ts.signIn(t, provided)
	if u := ts.user(t, id); u.PictureID != nil || u.AvatarURL != "" || !u.OwnPicture {
		t.Errorf("removed picture: %+v", u)
	}
}

func TestSetNameRejects(t *testing.T) {
	ts := newTestService(t)
	id := ts.signIn(t, ada)
	for _, name := range []string{"", "  ", "a\x00b", "a\nb", strings.Repeat("é", maxNameLength+1)} {
		if err := ts.SetName(t.Context(), id, name); !errors.Is(err, ErrInvalidName) {
			t.Errorf("SetName(%q): %v", name, err)
		}
	}
	if err := ts.SetName(t.Context(), id, strings.Repeat("é", maxNameLength)); err != nil {
		t.Error(err)
	}
}

func TestPictures(t *testing.T) {
	ts := newTestService(t)
	id := ts.signIn(t, ada)
	set := func(picture []byte) uuid.UUID {
		t.Helper()
		if err := ts.SetPicture(t.Context(), id, picture); err != nil {
			t.Fatal(err)
		}
		return *ts.user(t, id).PictureID
	}

	first := testPNG(t, maxPictureSide, maxPictureSide)
	firstID := set(first)
	if p, err := ts.Picture(t.Context(), firstID); err != nil || p.Type != "image/png" || !bytes.Equal(p.Image, first) {
		t.Errorf("got %s, %d bytes, %v", p.Type, len(p.Image), err)
	}

	for what, bad := range map[string][]byte{
		"nothing":        nil,
		"text":           []byte("<svg/>"),
		"too wide":       testPNG(t, maxPictureSide+1, 1),
		"too many bytes": append(testPNG(t, 8, 8), make([]byte, MaxPictureSize)...),
	} {
		if err := ts.SetPicture(t.Context(), id, bad); !errors.Is(err, ErrInvalidPicture) {
			t.Errorf("%s: %v", what, err)
		}
	}
	if got := *ts.user(t, id).PictureID; got != firstID {
		t.Error("a refused picture replaced the old one")
	}

	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	secondID := set(b.Bytes())
	if secondID == firstID {
		t.Error("a new picture kept the old id")
	}
	if _, err := ts.Picture(t.Context(), firstID); !errors.Is(err, ErrNotFound) {
		t.Errorf("the old picture: %v", err)
	}
	if p, err := ts.Picture(t.Context(), secondID); err != nil || p.Type != "image/jpeg" {
		t.Errorf("got %s, %v", p.Type, err)
	}
}

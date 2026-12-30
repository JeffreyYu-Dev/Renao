package httpapi

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"strings"
	"testing"

	"server/internal/auth"
)

// putPicture sends a picture, and returns the user in the reply.
func (ts *testServer) putPicture(t *testing.T, bearer string, picture []byte) (auth.User, int) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "PUT", ts.URL+"/me/picture", bytes.NewReader(picture))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var user auth.User
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&user); err != nil {
			t.Fatal(err)
		}
	}
	return user, resp.StatusCode
}

func TestChangeName(t *testing.T) {
	ts := newTestServer(t)
	mac := ts.signInApp(t, "desktop", desktopRedirect, "Mac")
	change := request{method: "PATCH", path: "/me", bearer: mac.AccessToken, body: map[string]string{"name": "Countess"}}
	var user auth.User
	if status := ts.send(t, http.DefaultClient, change, &user); status != http.StatusOK || user.Name != "Countess" {
		t.Errorf("got %d, %+v", status, user)
	}
	change.body = map[string]string{"name": " "}
	ts.want(t, http.DefaultClient, change, http.StatusBadRequest)
	change.body = "Countess"
	ts.want(t, http.DefaultClient, change, http.StatusBadRequest)
}

func TestChangePicture(t *testing.T) {
	ts := newTestServer(t)
	mac := ts.signInApp(t, "desktop", desktopRedirect, "Mac")

	// Bigger than any other body can be.
	noise := image.NewGray(image.Rect(0, 0, 512, 512))
	for i := range noise.Pix {
		noise.Pix[i] = byte(i * i >> 3)
	}
	var picture bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.NoCompression}).Encode(&picture, noise); err != nil {
		t.Fatal(err)
	}
	user, status := ts.putPicture(t, mac.AccessToken, picture.Bytes())
	if status != http.StatusOK || !user.OwnPicture || !strings.HasPrefix(user.AvatarURL, ts.URL+"/pictures/") {
		t.Fatalf("got %d, %+v", status, user)
	}

	resp, err := http.Get(user.AvatarURL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || !bytes.Equal(got, picture.Bytes()) || resp.Header.Get("Content-Type") != "image/png" {
		t.Errorf("got %s, %d bytes, %v", resp.Header.Get("Content-Type"), len(got), err)
	}

	for _, bad := range [][]byte{[]byte("not a picture"), make([]byte, 2*auth.MaxPictureSize)} {
		if _, status := ts.putPicture(t, mac.AccessToken, bad); status != http.StatusBadRequest {
			t.Errorf("%d bytes: got %d", len(bad), status)
		}
	}

	remove := request{method: "DELETE", path: "/me/picture", bearer: mac.AccessToken}
	if status := ts.send(t, http.DefaultClient, remove, &user); status != http.StatusOK || user.AvatarURL != "" {
		t.Errorf("remove: got %d, %+v", status, user)
	}
	for _, path := range []string{strings.TrimPrefix(resp.Request.URL.Path, ts.URL), "/pictures/nope"} {
		ts.want(t, http.DefaultClient, request{method: "GET", path: path}, http.StatusNotFound)
	}
}

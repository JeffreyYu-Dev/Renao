package session

import (
	"testing"
)

func TestChangeProfile(t *testing.T) {
	account, fake, _ := newTestAccount(t, "r")
	statuses := account.Watch(t.Context())
	expect(t, statuses, Status{State: SignedIn, User: ada})

	if err := account.SetName(t.Context(), "Countess"); err != nil {
		t.Fatal(err)
	}
	user := ada
	user.Name = "Countess"
	expect(t, statuses, Status{State: SignedIn, User: user})

	if picture, err := account.Picture(t.Context()); err != nil || picture != nil {
		t.Errorf("before there is one: got %q, %v", picture, err)
	}
	// An access token that ended is replaced, and the picture sent again.
	account.client.access = "expired"
	if err := account.SetPicture(t.Context(), []byte("pixels")); err != nil {
		t.Fatal(err)
	}
	user.Picture, user.OwnPicture = account.client.server.String()+"/pictures/1", true
	expect(t, statuses, Status{State: SignedIn, User: user})
	if picture, err := account.Picture(t.Context()); err != nil || string(picture) != "pixels" {
		t.Errorf("got %q, %v", picture, err)
	}

	if err := account.SetPicture(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	user.Picture = ""
	expect(t, statuses, Status{State: SignedIn, User: user})

	fake.setDown(true)
	if err := account.SetName(t.Context(), "Ada"); err == nil {
		t.Error("the name changed without the server")
	}
}

func TestDownloadOnlyOverHTTPS(t *testing.T) {
	account, fake, _ := newTestAccount(t, "")
	for _, address := range []string{"http://example.com/1.png", "file:///etc/hosts", "nope"} {
		if _, err := account.client.download(t.Context(), address); err == nil {
			t.Errorf("%s was downloaded", address)
		}
	}
	if fake.requestCount() != 0 {
		t.Error("the server was asked")
	}
}

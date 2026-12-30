package auth

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// serve answers each path with the JSON in routes.
func serve(t *testing.T, routes map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestGitHubProfile(t *testing.T) {
	const user = `{"id": 7, "login": "ada", "name": null, "email": "public@example.com", "avatar_url": "https://a/7"}`
	for name, test := range map[string]struct{ emails, want string }{
		"primary":    {`[{"email":"b@x.com","verified":true},{"email":"a@x.com","primary":true,"verified":true}]`, "a@x.com"},
		"unverified": {`[{"email":"a@x.com","primary":true,"verified":false}]`, ""},
		"none":       {`[]`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := serve(t, map[string]string{"/user": user, "/user/emails": test.emails})
			got, err := gitHubProfile(t.Context(), srv.Client(), srv.URL)
			want := Profile{Provider: "github", ID: "7", Name: "ada", Email: test.want, AvatarURL: "https://a/7"}
			if err != nil || got != want {
				t.Errorf("got %+v, %v, want %+v", got, err, want)
			}
		})
	}

	srv := serve(t, nil)
	if _, err := gitHubProfile(t.Context(), srv.Client(), srv.URL); err == nil {
		t.Error("a failed request gave no error")
	}
}

func TestGoogleProfile(t *testing.T) {
	for name, test := range map[string]struct{ verified, want string }{
		"verified":   {"true", "a@x.com"},
		"unverified": {"false", ""},
	} {
		t.Run(name, func(t *testing.T) {
			srv := serve(t, map[string]string{"/v1/userinfo": `{"sub":"9","name":"Ada","email":"a@x.com","email_verified":` + test.verified + `,"picture":"https://p/9"}`})
			got, err := googleProfile(t.Context(), srv.Client(), srv.URL)
			want := Profile{Provider: "google", ID: "9", Name: "Ada", Email: test.want, AvatarURL: "https://p/9"}
			if err != nil || got != want {
				t.Errorf("got %+v, %v, want %+v", got, err, want)
			}
		})
	}
}

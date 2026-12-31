package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"server/internal/auth"
	"server/internal/database/databasetest"
	"server/internal/files"
	"server/internal/keys"
	"server/internal/libraries"
)

const mobileRedirect = "renao://auth/callback"

var testMasterKey = []byte("the master key that tests use...")

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

// A testServer is the API, with a stand-in for GitHub that signs in as email.
type testServer struct {
	*httptest.Server
	db      *pgxpool.Pool
	files   *swappedBucket
	service *files.Service
	email   string
	deny    bool
}

// swappedBucket can be replaced by another one while the server runs.
type swappedBucket struct{ files.Bucket }

// newTestServer returns a running server. Each of configure can change how it serves.
func newTestServer(t *testing.T, configure ...func(*http.Server)) *testServer {
	t.Helper()
	ts := &testServer{db: databasetest.New(t), files: &swappedBucket{newTestBucket(t)}, email: "ada@example.com"}

	mux := http.NewServeMux()
	challenges := map[string]string{}
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		answer := url.Values{"state": {q.Get("state")}}
		if ts.deny {
			answer.Set("error", "access_denied")
		} else {
			answer.Set("code", "provider-code")
			challenges["provider-code"] = q.Get("code_challenge")
		}
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+answer.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if challenges[r.FormValue("code")] != oauth2.S256ChallengeFromVerifier(r.FormValue("code_verifier")) {
			http.Error(w, "bad verifier", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"provider-token","token_type":"bearer"}`))
	})
	provider := httptest.NewServer(mux)
	t.Cleanup(provider.Close)

	ts.service = files.NewService(ts.db, ts.files, 1<<40)

	signer, err := auth.NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := keys.NewLocal(testMasterKey)
	if err != nil {
		t.Fatal(err)
	}
	ts.Server = httptest.NewUnstartedServer(nil)
	public, err := url.Parse("http://" + ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	ts.Config.Handler, err = New(Options{
		Auth:       auth.NewService(ts.db, signer),
		Libraries:  libraries.NewService(ts.db, wrapper),
		Files:      ts.service,
		Signer:     signer,
		SignOfLife: 50 * time.Millisecond,
		Providers: map[string]auth.Provider{"github": {
			OAuth: oauth2.Config{
				ClientID: "id",
				Endpoint: oauth2.Endpoint{AuthURL: provider.URL + "/authorize", TokenURL: provider.URL + "/token"},
			},
			Profile: func(context.Context, *http.Client) (auth.Profile, error) {
				return auth.Profile{Provider: "github", ID: ts.email, Name: "Ada", Email: ts.email}, nil
			},
		}},
		PublicURL:         public,
		WebURL:            public.JoinPath("healthz"),
		MobileRedirectURI: mobileRedirect,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range configure {
		change(ts.Config)
	}
	ts.Start()
	t.Cleanup(ts.Close)
	return ts
}

// browser returns a client that keeps cookies, and stops at redirects that leave
// for an app.
func browser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: func(r *http.Request, _ []*http.Request) error {
		if r.URL.Path == "/callback" || r.URL.Scheme == "renao" {
			return http.ErrUseLastResponse
		}
		return nil
	}}
}

type request struct {
	method, path, bearer string
	body                 any
	header               http.Header
}

// send returns the response's status, and its body in out if that isn't nil.
func (ts *testServer) send(t *testing.T, client *http.Client, r request, out any) int {
	t.Helper()
	var body strings.Builder
	if r.body != nil {
		if err := json.NewEncoder(&body).Encode(r.body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), r.method, ts.URL+r.path, strings.NewReader(body.String()))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range r.header {
		req.Header[k] = v
	}
	if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode
}

func (ts *testServer) want(t *testing.T, client *http.Client, r request, status int) {
	t.Helper()
	if got := ts.send(t, client, r, nil); got != status {
		t.Errorf("%s %s: got %d, want %d", r.method, r.path, got, status)
	}
}

func appLogin(device, redirect, verifier string) request {
	return request{method: "GET", path: "/auth/github?" + url.Values{
		"client":         {device},
		"redirect_uri":   {redirect},
		"state":          {"app-state"},
		"code_challenge": {oauth2.S256ChallengeFromVerifier(verifier)},
	}.Encode()}
}

// appCallback signs in for an app, and returns what the app is sent.
func (ts *testServer) appCallback(t *testing.T, device, redirect, verifier string) url.Values {
	t.Helper()
	resp, err := browser(t).Get(ts.URL + appLogin(device, redirect, verifier).path)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	location := resp.Header.Get("Location")
	if !strings.HasPrefix(location, redirect+"?") {
		t.Fatalf("got %d to %q, want a redirect to %s", resp.StatusCode, location, redirect)
	}
	u, err := url.Parse(location)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("state"); got != "app-state" {
		t.Errorf("state = %q", got)
	}
	return u.Query()
}

func (ts *testServer) signInApp(t *testing.T, device, redirect, name string) tokenResponse {
	t.Helper()
	verifier := oauth2.GenerateVerifier()
	code := ts.appCallback(t, device, redirect, verifier).Get("code")
	var tokens tokenResponse
	status := ts.send(t, http.DefaultClient, request{method: "POST", path: "/auth/token", body: map[string]string{
		"code": code, "code_verifier": verifier, "device_name": name,
	}}, &tokens)
	if status != http.StatusOK || tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.ExpiresIn != 900 {
		t.Fatalf("got %d, %+v", status, tokens)
	}
	return tokens
}

const desktopRedirect = "http://127.0.0.1:49152/callback"

func TestWebSignIn(t *testing.T) {
	ts := newTestServer(t)
	client := browser(t)
	ts.want(t, client, request{method: "GET", path: "/me"}, http.StatusUnauthorized)
	ts.want(t, client, request{method: "GET", path: "/auth/github"}, http.StatusNoContent) // ends at WebURL

	var user auth.User
	if status := ts.send(t, client, request{method: "GET", path: "/me"}, &user); status != http.StatusOK || user.Email != "ada@example.com" {
		t.Fatalf("/me: got %d, %+v", status, user)
	}
	ts.want(t, client, request{method: "POST", path: "/auth/refresh"}, http.StatusNoContent)
	ts.want(t, client, request{method: "GET", path: "/me"}, http.StatusOK)

	ts.want(t, client, request{method: "POST", path: "/auth/logout"}, http.StatusNoContent)
	ts.want(t, client, request{method: "GET", path: "/me"}, http.StatusUnauthorized)
	ts.want(t, client, request{method: "POST", path: "/auth/refresh"}, http.StatusUnauthorized)
}

func TestCookies(t *testing.T) {
	ts := newTestServer(t)
	client := browser(t)
	client.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		if r.URL.Path == "/healthz" {
			return http.ErrUseLastResponse
		}
		return nil
	}
	resp, err := client.Get(ts.URL + "/auth/github")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	paths := map[string]string{}
	for _, c := range resp.Cookies() {
		if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
			t.Errorf("%s: HttpOnly = %v, SameSite = %v", c.Name, c.HttpOnly, c.SameSite)
		}
		paths[c.Name] = c.Path
	}
	if paths[accessCookie] != "/" || paths[refreshCookie] != "/auth" {
		t.Errorf("cookie paths = %v", paths)
	}
}

func TestDevices(t *testing.T) {
	ts := newTestServer(t)
	client := http.DefaultClient
	mac := ts.signInApp(t, "desktop", desktopRedirect, "Ada's Mac")
	phone := ts.signInApp(t, "mobile", mobileRedirect, "Ada's phone")
	ts.email = "bob@example.com"
	bob := ts.signInApp(t, "desktop", desktopRedirect, "Bob's PC")

	var list struct {
		Sessions []struct {
			ID         string `json:"id"`
			DeviceName string `json:"device_name"`
			DeviceType string `json:"device_type"`
			Current    bool   `json:"current"`
		} `json:"sessions"`
	}
	ts.send(t, client, request{method: "GET", path: "/sessions", bearer: mac.AccessToken}, &list)
	if len(list.Sessions) != 2 {
		t.Fatalf("sessions = %+v, want Ada's two", list.Sessions)
	}
	var phoneID string
	for _, s := range list.Sessions {
		if s.Current != (s.DeviceName == "Ada's Mac") {
			t.Errorf("wrong current session: %+v", s)
		}
		if s.DeviceType == "mobile" {
			phoneID = s.ID
		}
	}

	end := request{method: "DELETE", path: "/sessions/" + phoneID, bearer: bob.AccessToken}
	ts.want(t, client, end, http.StatusNotFound)
	ts.want(t, client, request{method: "GET", path: "/me", bearer: phone.AccessToken}, http.StatusOK)
	end.bearer = mac.AccessToken
	ts.want(t, client, end, http.StatusNoContent)
	ts.want(t, client, request{method: "GET", path: "/me", bearer: phone.AccessToken}, http.StatusUnauthorized)
	end.path = "/sessions/nope"
	ts.want(t, client, end, http.StatusNotFound)

	refresh := request{method: "POST", path: "/auth/refresh", body: map[string]string{"refresh_token": mac.RefreshToken}}
	if status := ts.send(t, client, refresh, &mac); status != http.StatusOK {
		t.Fatalf("refresh: got %d", status)
	}
	ts.want(t, client, request{method: "POST", path: "/auth/logout-all", bearer: mac.AccessToken}, http.StatusNoContent)
	ts.want(t, client, request{method: "GET", path: "/me", bearer: mac.AccessToken}, http.StatusUnauthorized)
	ts.want(t, client, request{method: "GET", path: "/me", bearer: bob.AccessToken}, http.StatusOK)
}

func TestProtectedRoutes(t *testing.T) {
	ts := newTestServer(t)
	for _, r := range []request{
		{method: "GET", path: "/me"},
		{method: "PATCH", path: "/me"},
		{method: "PUT", path: "/me/picture"},
		{method: "DELETE", path: "/me/picture"},
		{method: "GET", path: "/sessions"},
		{method: "DELETE", path: "/sessions/x"},
		{method: "POST", path: "/auth/logout-all"},
		{method: "GET", path: "/me", bearer: "nope"},
		{method: "GET", path: "/me", header: http.Header{"Authorization": {"Basic abc"}}},
	} {
		ts.want(t, http.DefaultClient, r, http.StatusUnauthorized)
	}
}

func TestStartLoginRejects(t *testing.T) {
	ts := newTestServer(t)
	v := oauth2.GenerateVerifier()
	for _, redirect := range []string{
		"",
		"https://evil.example/callback",
		"http://evil.example:80/callback",
		"http://127.0.0.1.evil.example:80/callback",
		"http://127.0.0.1@evil.example:80/callback",
		"http://user@127.0.0.1:80/callback",
		"http://127.0.0.1/callback",
		"http://127.0.0.1:80/other",
		"http://localhost:80/callback",
		"javascript:alert(1)",
		mobileRedirect,
	} {
		ts.want(t, browser(t), appLogin("desktop", redirect, v), http.StatusBadRequest)
	}
	ts.want(t, browser(t), appLogin("mobile", desktopRedirect, v), http.StatusBadRequest)
	ts.want(t, browser(t), request{method: "GET", path: "/auth/github?client=toaster"}, http.StatusBadRequest)
	ts.want(t, browser(t), request{method: "GET", path: "/auth/github?client=desktop&state=s&redirect_uri=" + url.QueryEscape(desktopRedirect)}, http.StatusBadRequest)
	ts.want(t, browser(t), request{method: "GET", path: "/auth/myspace"}, http.StatusNotFound)
}

func TestLoginAsksWhichAccount(t *testing.T) {
	ts := newTestServer(t)
	client := browser(t)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Get(ts.URL + "/auth/github")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	u, err := resp.Location()
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("prompt"); got != "select_account" {
		t.Errorf("prompt = %q, want select_account", got)
	}
}

func TestCallbackNeedsItsOwnBrowser(t *testing.T) {
	ts := newTestServer(t)
	ts.want(t, browser(t), request{method: "GET", path: "/auth/github/callback?code=provider-code&state=guess"}, http.StatusBadRequest)

	client := browser(t)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	ts.want(t, client, request{method: "GET", path: "/auth/github"}, http.StatusFound)
	ts.want(t, client, request{method: "GET", path: "/auth/github/callback?code=provider-code&state=guess"}, http.StatusBadRequest)
}

func TestFailedSignInReachesApp(t *testing.T) {
	ts := newTestServer(t)
	ts.email = ""
	if got := ts.appCallback(t, "desktop", desktopRedirect, "v").Get("error"); got != "unverified_email" {
		t.Errorf("no verified email: error = %q", got)
	}
	ts.want(t, browser(t), request{method: "GET", path: "/auth/github"}, http.StatusForbidden)

	ts.deny = true
	if got := ts.appCallback(t, "desktop", desktopRedirect, "v").Get("error"); got != "access_denied" {
		t.Errorf("cancelled: error = %q", got)
	}
	ts.want(t, browser(t), request{method: "GET", path: "/auth/github"}, http.StatusBadRequest)
}

func TestOtherSitesCantPost(t *testing.T) {
	ts := newTestServer(t)
	client := browser(t)
	ts.want(t, client, request{method: "GET", path: "/auth/github"}, http.StatusNoContent)

	evil := http.Header{"Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}
	ts.want(t, client, request{method: "POST", path: "/auth/logout-all", header: evil}, http.StatusForbidden)
	ts.want(t, client, request{method: "GET", path: "/me"}, http.StatusOK)
}

func TestBadBodies(t *testing.T) {
	ts := newTestServer(t)
	huge := map[string]string{"refresh_token": strings.Repeat("x", maxBodySize)}
	ts.want(t, http.DefaultClient, request{method: "POST", path: "/auth/refresh", body: huge}, http.StatusBadRequest)
	ts.want(t, http.DefaultClient, request{method: "POST", path: "/auth/refresh", body: "text"}, http.StatusBadRequest)
	ts.want(t, http.DefaultClient, request{method: "POST", path: "/auth/refresh"}, http.StatusUnauthorized)
	ts.want(t, http.DefaultClient, request{method: "POST", path: "/auth/token", body: map[string]string{}}, http.StatusBadRequest)
}

func TestBrowserName(t *testing.T) {
	for userAgent, want := range map[string]string{
		"Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36":                   "Chrome on macOS",
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 Edg/140.0.0.0":           "Edge on Windows",
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1": "Safari on iPhone",
		"Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0":                                                                  "Firefox on Linux",
		"curl/8": "Web browser",
	} {
		if got := browserName(userAgent); got != want {
			t.Errorf("browserName(%q) = %q, want %q", userAgent, got, want)
		}
	}
}

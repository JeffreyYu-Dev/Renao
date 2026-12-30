package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/endpoints"
)

// Provider is a service people can sign in with.
type Provider struct {
	OAuth oauth2.Config
	// Profile reads the signed-in person's profile. client adds their token to
	// each request.
	Profile func(ctx context.Context, client *http.Client) (Profile, error)
}

// GitHub returns the provider for a GitHub OAuth app.
func GitHub(clientID, clientSecret string) Provider {
	return Provider{
		OAuth: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     endpoints.GitHub,
			Scopes:       []string{"read:user", "user:email"},
		},
		Profile: func(ctx context.Context, client *http.Client) (Profile, error) {
			return gitHubProfile(ctx, client, "https://api.github.com")
		},
	}
}

// Google returns the provider for a Google OAuth client.
func Google(clientID, clientSecret string) Provider {
	return Provider{
		OAuth: oauth2.Config{
			ClientID:     clientID,
			ClientSecret: clientSecret,
			Endpoint:     endpoints.Google,
			Scopes:       []string{"openid", "email", "profile"},
		},
		Profile: func(ctx context.Context, client *http.Client) (Profile, error) {
			return googleProfile(ctx, client, "https://openidconnect.googleapis.com")
		},
	}
}

func gitHubProfile(ctx context.Context, client *http.Client, baseURL string) (Profile, error) {
	var user struct {
		ID        int64  `json:"id"`
		Login     string `json:"login"`
		Name      string `json:"name"`
		AvatarURL string `json:"avatar_url"`
	}
	if err := getJSON(ctx, client, baseURL+"/user", &user); err != nil {
		return Profile{}, err
	}
	if user.ID == 0 {
		return Profile{}, fmt.Errorf("github user has no id")
	}

	// The email in /user is only the public one, and may be missing.
	var emails []struct {
		Email    string `json:"email"`
		Primary  bool   `json:"primary"`
		Verified bool   `json:"verified"`
	}
	if err := getJSON(ctx, client, baseURL+"/user/emails", &emails); err != nil {
		return Profile{}, err
	}

	profile := Profile{
		Provider:  "github",
		ID:        strconv.FormatInt(user.ID, 10),
		Name:      user.Name,
		AvatarURL: user.AvatarURL,
	}
	if profile.Name == "" {
		profile.Name = user.Login
	}
	for _, e := range emails {
		if e.Primary && e.Verified {
			profile.Email = e.Email
		}
	}
	return profile, nil
}

func googleProfile(ctx context.Context, client *http.Client, baseURL string) (Profile, error) {
	var user struct {
		ID            string `json:"sub"`
		Name          string `json:"name"`
		Email         string `json:"email"`
		EmailVerified bool   `json:"email_verified"`
		Picture       string `json:"picture"`
	}
	if err := getJSON(ctx, client, baseURL+"/v1/userinfo", &user); err != nil {
		return Profile{}, err
	}
	if user.ID == "" {
		return Profile{}, fmt.Errorf("google user has no id")
	}
	profile := Profile{Provider: "google", ID: user.ID, Name: user.Name, AvatarURL: user.Picture}
	if user.EmailVerified {
		profile.Email = user.Email
	}
	if profile.Name == "" {
		profile.Name = user.Email
	}
	return profile, nil
}

func getJSON(ctx context.Context, client *http.Client, url string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v); err != nil {
		return fmt.Errorf("GET %s: %w", url, err)
	}
	return nil
}

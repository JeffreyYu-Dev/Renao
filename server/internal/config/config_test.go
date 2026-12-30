package config

import (
	"strings"
	"testing"
)

func setAll(t *testing.T, env map[string]string) {
	for _, name := range []string{
		"ADDR", "DATABASE_URL", "JWT_SECRET", "PUBLIC_URL", "WEB_URL", "MOBILE_REDIRECT_URI",
		"GITHUB_CLIENT_ID", "GITHUB_CLIENT_SECRET", "GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET",
	} {
		t.Setenv(name, env[name])
	}
}

func TestLoad(t *testing.T) {
	setAll(t, map[string]string{
		"DATABASE_URL": "postgres://db", "JWT_SECRET": "secret", "PUBLIC_URL": "https://api.example.com",
		"GITHUB_CLIENT_ID": "id", "GITHUB_CLIENT_SECRET": "secret",
	})
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.WebURL.String() != "https://api.example.com" || c.Addr != "localhost:8080" {
		t.Errorf("config = %+v", c)
	}
	if _, ok := c.Providers["github"]; !ok || len(c.Providers) != 1 {
		t.Errorf("providers = %v, want only github", c.Providers)
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	setAll(t, map[string]string{"PUBLIC_URL": "example.com", "GOOGLE_CLIENT_ID": "id"})
	_, err := Load()
	if err == nil {
		t.Fatal("bad settings were accepted")
	}
	for _, want := range []string{"DATABASE_URL", "JWT_SECRET", "PUBLIC_URL", "GOOGLE_CLIENT_SECRET", "no sign-in provider"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error doesn't mention %s: %v", want, err)
		}
	}
}

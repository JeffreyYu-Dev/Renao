// Package config reads the server's settings from the environment.
package config

import (
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"

	"server/internal/auth"
	"server/internal/bucket"
	"server/internal/keys"
)

// Config is the server's settings. .env.example describes each one.
type Config struct {
	Addr              string
	DatabaseURL       string
	JWTSecret         []byte
	MasterKey         []byte
	PublicURL         *url.URL
	WebURL            *url.URL
	MobileRedirectURI string
	Providers         map[string]auth.Provider
	Bucket            bucket.Settings
}

// Load reads the settings, and reports everything that's wrong with them.
func Load() (Config, error) {
	var errs []error
	required := func(name string) string {
		value := os.Getenv(name)
		if value == "" {
			errs = append(errs, fmt.Errorf("%s is not set", name))
		}
		return value
	}
	key := func(name string) []byte {
		value := required(name)
		key, err := hex.DecodeString(value)
		if value != "" && (err != nil || len(key) != keys.Size) {
			errs = append(errs, fmt.Errorf("%s must be %d hex characters", name, 2*keys.Size))
		}
		return key
	}
	origin := func(name, fallback string) *url.URL {
		u, err := url.Parse(cmp.Or(os.Getenv(name), fallback))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("%s must be an http or https URL", name))
			return &url.URL{}
		}
		return u
	}

	c := Config{
		Addr:              cmp.Or(os.Getenv("ADDR"), "localhost:8080"),
		DatabaseURL:       required("DATABASE_URL"),
		JWTSecret:         []byte(required("JWT_SECRET")),
		MasterKey:         key("MASTER_KEY"),
		PublicURL:         origin("PUBLIC_URL", "http://localhost:8080"),
		MobileRedirectURI: os.Getenv("MOBILE_REDIRECT_URI"),
		Providers:         map[string]auth.Provider{},
	}
	c.WebURL = origin("WEB_URL", c.PublicURL.String())

	c.Bucket = bucket.Settings{
		URL:    origin("BUCKET_URL", ""),
		Region: cmp.Or(os.Getenv("BUCKET_REGION"), "auto"),
		Name:   required("BUCKET_NAME"),
		Key:    required("BUCKET_KEY"),
		Secret: required("BUCKET_SECRET"),
	}
	c.Bucket.PublicURL = c.Bucket.URL
	if os.Getenv("BUCKET_PUBLIC_URL") != "" {
		c.Bucket.PublicURL = origin("BUCKET_PUBLIC_URL", "")
	}

	for _, p := range []struct {
		name, env string
		provider  func(id, secret string) auth.Provider
	}{
		{"github", "GITHUB", auth.GitHub},
		{"google", "GOOGLE", auth.Google},
	} {
		id, secret := os.Getenv(p.env+"_CLIENT_ID"), os.Getenv(p.env+"_CLIENT_SECRET")
		switch {
		case id != "" && secret != "":
			c.Providers[p.name] = p.provider(id, secret)
		case id != "" || secret != "":
			errs = append(errs, fmt.Errorf("%s_CLIENT_ID and %[1]s_CLIENT_SECRET must be set together", p.env))
		}
	}
	if len(c.Providers) == 0 {
		errs = append(errs, errors.New("no sign-in provider is set up"))
	}
	return c, errors.Join(errs...)
}

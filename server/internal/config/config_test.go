package config

import (
	"bytes"
	"strings"
	"testing"
)

func setAll(t *testing.T, env map[string]string) {
	for _, name := range []string{
		"ADDR", "DATABASE_URL", "JWT_SECRET", "MASTER_KEY", "PUBLIC_URL", "WEB_URL", "MOBILE_REDIRECT_URI",
		"GITHUB_CLIENT_ID", "GITHUB_CLIENT_SECRET", "GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET",
		"BUCKET_URL", "BUCKET_PUBLIC_URL", "BUCKET_REGION", "BUCKET_NAME", "BUCKET_KEY", "BUCKET_SECRET",
		"BUCKET_CLEANUP_KEY", "BUCKET_CLEANUP_SECRET", "STORAGE_LIMIT_GB",
	} {
		t.Setenv(name, env[name])
	}
}

// good has everything that's required.
func good() map[string]string {
	return map[string]string{
		"DATABASE_URL": "postgres://db", "JWT_SECRET": "secret", "PUBLIC_URL": "https://api.example.com",
		"MASTER_KEY":       strings.Repeat("0a", 32),
		"GITHUB_CLIENT_ID": "id", "GITHUB_CLIENT_SECRET": "secret",
		"BUCKET_URL": "http://seaweedfs:8333", "BUCKET_NAME": "renao", "BUCKET_KEY": "key", "BUCKET_SECRET": "secret",
	}
}

func TestLoad(t *testing.T) {
	setAll(t, good())
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.WebURL.String() != "https://api.example.com" || c.Addr != "localhost:8080" {
		t.Errorf("config = %+v", c)
	}
	if c.StorageLimit != 500_000_000_000 || c.Cleanup != nil {
		t.Errorf("the limit is %d, and somebody may delete: %v", c.StorageLimit, c.Cleanup)
	}
	if !bytes.Equal(c.MasterKey, bytes.Repeat([]byte{10}, 32)) {
		t.Errorf("the master key has %d bytes, or others", len(c.MasterKey))
	}
	if _, ok := c.Providers["github"]; !ok || len(c.Providers) != 1 {
		t.Errorf("providers = %v, want only github", c.Providers)
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	setAll(t, map[string]string{"PUBLIC_URL": "example.com", "GOOGLE_CLIENT_ID": "id", "BUCKET_CLEANUP_KEY": "key", "STORAGE_LIMIT_GB": "0"})
	_, err := Load()
	if err == nil {
		t.Fatal("bad settings were accepted")
	}
	for _, want := range []string{"DATABASE_URL", "JWT_SECRET", "MASTER_KEY", "PUBLIC_URL", "GOOGLE_CLIENT_SECRET", "no sign-in provider",
		"BUCKET_URL", "BUCKET_NAME", "BUCKET_KEY", "BUCKET_SECRET", "BUCKET_CLEANUP_SECRET", "STORAGE_LIMIT_GB"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error doesn't mention %s: %v", want, err)
		}
	}
}

func TestCleanupCredentials(t *testing.T) {
	env := good()
	env["BUCKET_CLEANUP_KEY"], env["BUCKET_CLEANUP_SECRET"], env["STORAGE_LIMIT_GB"] = "other key", "other secret", "2"
	setAll(t, env)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.Cleanup == nil || c.Cleanup.Key != "other key" || c.Cleanup.Secret != "other secret" || c.Cleanup.Name != "renao" || c.Bucket.Key != "key" {
		t.Errorf("got %+v and %+v", c.Cleanup, c.Bucket)
	}
	if c.StorageLimit != 2_000_000_000 {
		t.Errorf("the limit is %d", c.StorageLimit)
	}
}

func TestBadMasterKey(t *testing.T) {
	for _, bad := range []string{"secret", strings.Repeat("0a", 31), strings.Repeat("0a", 33), strings.Repeat("zz", 32)} {
		setAll(t, map[string]string{"MASTER_KEY": bad})
		_, err := Load()
		if err == nil || !strings.Contains(err.Error(), "MASTER_KEY must be 64 hex characters") {
			t.Errorf("a key of %d characters: %v", len(bad), err)
		} else if strings.Contains(err.Error(), bad) {
			t.Error("the error has the key")
		}
	}
}

func TestBucket(t *testing.T) {
	env := good()
	setAll(t, env)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	b := c.Bucket
	if b.URL.String() != "http://seaweedfs:8333" || b.PublicURL.String() != b.URL.String() || b.Region != "auto" ||
		b.Name != "renao" || b.Key != "key" || b.Secret != "secret" {
		t.Errorf("got %+v", b)
	}
	env["BUCKET_PUBLIC_URL"], env["BUCKET_REGION"] = "http://localhost:8333", "eu"
	setAll(t, env)
	if c, err = Load(); err != nil || c.Bucket.PublicURL.String() != "http://localhost:8333" || c.Bucket.Region != "eu" {
		t.Errorf("got %+v, %v", c.Bucket, err)
	}
	env["BUCKET_PUBLIC_URL"] = "localhost:8333"
	setAll(t, env)
	if _, err = Load(); err == nil || !strings.Contains(err.Error(), "BUCKET_PUBLIC_URL") {
		t.Errorf("a bad address gave %v", err)
	}
}

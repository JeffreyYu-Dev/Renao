package config

import "testing"

func TestParseServerURL(t *testing.T) {
	for s, ok := range map[string]bool{
		"https://api.example.com":      true,
		"http://localhost:8080":        true,
		"http://127.0.0.1:8080":        true,
		"http://[::1]:8080":            true,
		"http://api.example.com":       false,
		"http://localhost.example.com": false,
		"api.example.com":              false,
		"ftp://localhost":              false,
	} {
		if _, err := parseServerURL(s); (err == nil) != ok {
			t.Errorf("parseServerURL(%q): %v", s, err)
		}
	}
}

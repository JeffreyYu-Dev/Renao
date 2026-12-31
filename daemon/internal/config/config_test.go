package config

import (
	"strings"
	"testing"
)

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

func TestLimits(t *testing.T) {
	for _, test := range []struct {
		name, value string
		want        int // -1 is an error
	}{
		{"RENAO_UPLOADS_AT_ONCE", "", 4},
		{"RENAO_UPLOADS_AT_ONCE", "1", 1},
		{"RENAO_UPLOADS_AT_ONCE", "16", 16},
		{"RENAO_UPLOADS_AT_ONCE", "0", -1},
		{"RENAO_UPLOADS_AT_ONCE", "17", -1},
		{"RENAO_UPLOADS_AT_ONCE", "-1", -1},
		{"RENAO_UPLOADS_AT_ONCE", "many", -1},
		{"RENAO_UPLOAD_LIMIT", "", 0},
		{"RENAO_UPLOAD_LIMIT", "1", 1000},
		{"RENAO_UPLOAD_LIMIT", "2500", 2_500_000},
		{"RENAO_UPLOAD_LIMIT", "0", -1},
		{"RENAO_UPLOAD_LIMIT", "-5", -1},
		{"RENAO_UPLOAD_LIMIT", "1.5", -1},
		{"RENAO_UPLOAD_LIMIT", "99999999999999999999", -1},
	} {
		t.Run(test.name+"="+test.value, func(t *testing.T) {
			t.Setenv(test.name, test.value)
			cfg, err := Load()
			got := map[string]int{"RENAO_UPLOADS_AT_ONCE": cfg.UploadsAtOnce, "RENAO_UPLOAD_LIMIT": cfg.UploadLimit}[test.name]
			if test.want < 0 {
				if err == nil || !strings.Contains(err.Error(), test.name) {
					t.Errorf("got %d, %v", got, err)
				}
			} else if err != nil || got != test.want {
				t.Errorf("got %d, %v, want %d", got, err, test.want)
			}
		})
	}
}

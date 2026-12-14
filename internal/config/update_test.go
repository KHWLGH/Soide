//go:build windows && amd64

package config

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.1.0", "0.1.0", 0},
		{"v0.1.0", "0.1.0", 0},
		{"v0.2.0", "0.1.9", 1},
		{"0.1.9", "0.2.0", -1},
		{"1.0.0", "0.9.9", 1},
		{"0.1.0", "0.1.0-rc.1", 1},
		{"0.1.0-rc.1", "0.1.0", -1},
		{"0.1.0-rc.2", "0.1.0-rc.1", 1},
		{"0.1.0-beta.10", "0.1.0-beta.2", 1},
		{"0.1.0+build1", "0.1.0+build2", 0},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCheckLatestReleaseStates(t *testing.T) {
	t.Run("update available", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.Header.Get("User-Agent"), "Soide/") {
				t.Errorf("unexpected User-Agent: %q", r.Header.Get("User-Agent"))
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v0.2.0","html_url":"https://github.com/KHWLGH/Soide/releases/tag/v0.2.0","published_at":"2026-12-20T08:00:00Z"}`))
		}))
		defer srv.Close()

		res, err := checkLatestReleaseFromURL(context.Background(), srv.URL, "0.1.0", srv.Client())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.HasUpdate || res.NoReleaseYet || res.LatestVersion != "0.2.0" || res.PublishedAt != "2026-12-20" {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.ReleaseURL != "https://github.com/KHWLGH/Soide/releases/tag/v0.2.0" {
			t.Fatalf("unexpected ReleaseURL: %q", res.ReleaseURL)
		}
	})

	t.Run("already latest and untrusted url fallback", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"v0.1.0","html_url":"https://evil.example/download"}`))
		}))
		defer srv.Close()

		res, err := checkLatestReleaseFromURL(context.Background(), srv.URL, "0.1.0", srv.Client())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.HasUpdate || res.NoReleaseYet || res.LatestVersion != "0.1.0" {
			t.Fatalf("unexpected result: %+v", res)
		}
		if res.ReleaseURL != ReleasesURL {
			t.Fatalf("expected fallback ReleasesURL %q, got %q", ReleasesURL, res.ReleaseURL)
		}
	})

	t.Run("404 no release yet", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		res, err := checkLatestReleaseFromURL(context.Background(), srv.URL, "0.1.0", srv.Client())
		if err != nil {
			t.Fatalf("expected nil error on 404, got %v", err)
		}
		if !res.NoReleaseYet || res.HasUpdate || res.ReleaseURL != ReleasesURL {
			t.Fatalf("unexpected 404 result: %+v", res)
		}
	})

	t.Run("403 rate limited", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		}))
		defer srv.Close()

		_, err := checkLatestReleaseFromURL(context.Background(), srv.URL, "0.1.0", srv.Client())
		if err == nil || !strings.Contains(err.Error(), "频率受限") {
			t.Fatalf("expected rate-limit error, got %v", err)
		}
	})
}

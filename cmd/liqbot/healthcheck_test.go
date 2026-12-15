package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestHealthcheck(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("up 1\n")) }))
	defer ok.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer bad.Close()
	down := httptest.NewServer(http.NotFoundHandler())
	downURL := down.URL
	down.Close() // nothing listens there any more

	c := &http.Client{Timeout: time.Second}
	for _, tc := range []struct {
		name, url string
		want      int
	}{
		{"200", ok.URL, 0},
		{"503", bad.URL, 1},
		{"no server", downURL, 1},
	} {
		if got := healthcheck(c, tc.url); got != tc.want {
			t.Errorf("%s: got exit %d, want %d", tc.name, got, tc.want)
		}
	}
}

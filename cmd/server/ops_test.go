package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIsUUID(t *testing.T) {
	for s, want := range map[string]bool{
		"0b2c6f4e-1d2a-4c3b-9e8f-0123456789ab": true,
		"0B2C6F4E-1D2A-4C3B-9E8F-0123456789AB": false, // callers lower-case first
		"0b2c6f4e1d2a4c3b9e8f0123456789ab":     false,
		"0b2c6f4e-1d2a-4c3b-9e8f-0123456789ag": false,
		"' OR 1=1 --":                          false,
		"":                                     false,
	} {
		if isUUID(s) != want {
			t.Errorf("isUUID(%q) != %v", s, want)
		}
	}
}

func TestWithToken(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	h := withToken("s3cret", ok)
	for _, c := range []struct {
		path, auth string
		want       int
	}{
		{"/api/v1/logs", "", 401},
		{"/api/v1/logs", "Bearer wrong", 401},
		{"/api/v1/logs", "Bearer s3cret", 204},
		{"/", "", 204},        // UI must load to ask for the token
		{"/healthz", "", 204}, // probes stay open
	} {
		r := httptest.NewRequest("GET", c.path, nil)
		if c.auth != "" {
			r.Header.Set("Authorization", c.auth)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s %q: got %d want %d", c.path, c.auth, w.Code, c.want)
		}
	}
	if withToken("", ok) == nil {
		t.Fatal("nil handler")
	}
}

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestLoginLogout(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	t.Setenv("TUNNELCOVE_CONFIG", p)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/me" && r.Header.Get("Authorization") == "Bearer tc_secret" {
			w.Write([]byte(`{"user":{"email":"a@example.com","plan":"free"}}`))
			return
		}
		http.Error(w, `{"error":{"code":"unauthorized"}}`, http.StatusUnauthorized)
	}))
	defer api.Close()
	t.Setenv("TUNNELCOVE_SERVER", api.URL)
	if savedToken() != "" {
		t.Fatal("expected no token")
	}
	if err := runLogin([]string{"tc_secret"}); err != nil {
		t.Fatal(err)
	}
	if got := savedToken(); got != "tc_secret" {
		t.Fatalf("token = %q", got)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("config mode %v, want 0600", fi.Mode().Perm())
	}
	if err := runLogout(); err != nil {
		t.Fatal(err)
	}
	if savedToken() != "" {
		t.Fatal("token not removed")
	}
	if err := runLogin([]string{"tc_wrong"}); err == nil || savedToken() != "" {
		t.Fatalf("invalid token should be refused and not saved: %v", err)
	}
	if runLogin(nil) == nil {
		t.Fatal("login without a token should fail")
	}
}

func TestBrowserLogin(t *testing.T) {
	t.Setenv("TUNNELCOVE_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	t.Setenv("TUNNELCOVE_NO_BROWSER", "1")
	polls := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/cli/login":
			w.WriteHeader(201)
			w.Write([]byte(`{"device_code":"dc_x","user_code":"ABCD-EFGH","verification_url":"https://example.test/account/cli?code=ABCD-EFGH","interval":1,"expires_in":30}`))
		case "/v1/cli/login/poll":
			if polls++; polls < 2 {
				w.WriteHeader(428)
				return
			}
			w.Write([]byte(`{"token":"tc_new","user":{"email":"a@example.com","plan":"free"}}`))
		}
	}))
	defer api.Close()
	if err := browserLogin(api.URL); err != nil {
		t.Fatal(err)
	}
	if savedToken() != "tc_new" {
		t.Fatalf("token = %q", savedToken())
	}
}

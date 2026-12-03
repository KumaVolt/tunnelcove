package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoginLogout(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "config.json")
	t.Setenv("TUNNELCOVE_CONFIG", p)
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
	if runLogin(nil) == nil {
		t.Fatal("login without a token should fail")
	}
}

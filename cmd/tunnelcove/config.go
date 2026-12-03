package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// config is saved in the user's config directory, e.g.
// ~/.config/tunnelcove/config.json on Linux and
// ~/Library/Application Support/tunnelcove/config.json on macOS.
type config struct {
	Token string `json:"token,omitempty"`
}

func configPath() (string, error) {
	if p := os.Getenv("TUNNELCOVE_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tunnelcove", "config.json"), nil
}

func loadConfig() config {
	var c config
	p, err := configPath()
	if err != nil {
		return c
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return c
	}
	_ = json.Unmarshal(b, &c)
	return c
}

func saveConfig(c config) (string, error) {
	p, err := configPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	// Written with owner-only permissions: the token gives access to the account.
	if err := os.WriteFile(p, append(b, '\n'), 0o600); err != nil {
		return "", err
	}
	return p, os.Chmod(p, 0o600)
}

func savedToken() string { return loadConfig().Token }

func runLogin(args []string) error {
	srv := env("TUNNELCOVE_SERVER", defaultServer)
	if len(args) == 0 {
		return browserLogin(srv)
	}
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: tunnelcove login            sign in with your browser\n       tunnelcove login <token>    save a token (servers, CI)")
	}
	token := strings.TrimSpace(args[0])
	acct, err := whoami(srv, token)
	if errors.Is(err, errBadToken) {
		return errors.New("that token isn't valid: it may have been deleted, or its account closed. Create a new one at https://tunnelcove.com/account/tokens")
	}
	c := loadConfig()
	c.Token = token
	p, err2 := saveConfig(c)
	if err2 != nil {
		return err2
	}
	if acct != nil {
		fmt.Printf("Signed in as %s (%s plan). Token saved to %s\n", acct.Email, acct.Plan, p)
	} else {
		fmt.Printf("Token saved to %s\n", p)
		if err != nil {
			fmt.Printf("Couldn't check it with %s right now (%v); it will be checked when a tunnel starts.\n", srv, err)
		}
	}
	fmt.Println("Now run: tunnelcove http 3000")
	return nil
}

var errBadToken = errors.New("invalid token")

type account struct {
	Email string `json:"email"`
	Plan  string `json:"plan"`
}

// whoami asks the hosted service which account a token belongs to. Servers
// without that API (self-hosted) answer 404, which gives (nil, nil).
func whoami(server, token string) (*account, error) {
	return whoamiTimeout(server, token, 10*time.Second)
}

func whoamiTimeout(server, token string, timeout time.Duration) (*account, error) {
	req, err := http.NewRequest(http.MethodGet, strings.TrimSuffix(server, "/")+"/v1/me", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "tunnelcove-cli/"+version)
	hc := &http.Client{Timeout: timeout}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
		var v struct {
			User account `json:"user"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&v); err != nil || v.User.Email == "" {
			return nil, nil
		}
		return &v.User, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errBadToken
	default:
		return nil, nil
	}
}

func runLogout() error {
	c := loadConfig()
	c.Token = ""
	p, err := saveConfig(c)
	if err != nil {
		return err
	}
	fmt.Printf("Token removed from %s\n", p)
	return nil
}

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: tunnelcove login <token>  (copy your token from https://tunnelcove.com/account)")
	}
	c := loadConfig()
	c.Token = strings.TrimSpace(args[0])
	p, err := saveConfig(c)
	if err != nil {
		return err
	}
	fmt.Printf("Token saved to %s\nNow run: tunnelcove http 3000\n", p)
	return nil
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

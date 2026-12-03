package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

// browserLogin signs the CLI in with a device code: it shows a short code,
// opens the approval page in the browser, and waits until the code is
// approved there. The new token is saved like "tunnelcove login <token>".
func browserLogin(server string) error {
	base := strings.TrimSuffix(server, "/")
	hc := &http.Client{Timeout: 15 * time.Second}
	host, _ := os.Hostname()
	if i := strings.IndexByte(host, '.'); i > 0 {
		host = host[:i]
	}
	var start struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URL        string `json:"verification_url"`
		Interval   int    `json:"interval"`
		ExpiresIn  int    `json:"expires_in"`
	}
	code, err := postJSON(hc, base+"/v1/cli/login", map[string]string{"hostname": host}, &start)
	if err != nil {
		return fmt.Errorf("could not start the login: %w", err)
	}
	if code == http.StatusNotFound {
		return errors.New("this server has no browser login; run: tunnelcove login <token>")
	}
	if code != http.StatusCreated || start.DeviceCode == "" {
		return fmt.Errorf("could not start the login (HTTP %d); you can also run: tunnelcove login <token>", code)
	}
	fmt.Printf("\nYour login code:  %s\n\n", start.UserCode)
	if openBrowser(start.URL) {
		fmt.Printf("A browser window should open. If not, open:\n  %s\n\n", start.URL)
	} else {
		fmt.Printf("Open this page on any device and sign in:\n  %s\n\n", start.URL)
	}
	fmt.Println("Waiting for you to approve the code there (Ctrl+C to cancel)...")

	interval := time.Duration(max(start.Interval, 1)) * time.Second
	deadline := time.Now().Add(time.Duration(max(start.ExpiresIn, 60)) * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(interval)
		var out struct {
			Token string  `json:"token"`
			User  account `json:"user"`
			Error struct {
				Code, Message string
			} `json:"error"`
		}
		code, err := postJSON(hc, base+"/v1/cli/login/poll", map[string]string{"device_code": start.DeviceCode}, &out)
		if err != nil {
			continue // network blip: keep waiting
		}
		switch code {
		case http.StatusPreconditionRequired:
			continue
		case http.StatusOK:
			c := loadConfig()
			c.Token = out.Token
			p, err := saveConfig(c)
			if err != nil {
				return err
			}
			fmt.Printf("\nSigned in as %s (%s plan). Token saved to %s\n", out.User.Email, out.User.Plan, p)
			fmt.Println("Now run: tunnelcove http 3000")
			return nil
		default:
			if out.Error.Message != "" {
				return errors.New(out.Error.Message)
			}
			return fmt.Errorf("login failed (HTTP %d)", code)
		}
	}
	return errors.New("the login code expired; run tunnelcove login again")
}

func postJSON(hc *http.Client, url string, in, out any) (int, error) {
	b, _ := json.Marshal(in)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "tunnelcove-cli/"+version)
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(out)
	return resp.StatusCode, nil
}

// openBrowser opens url in the default browser, unless this looks like an
// SSH session or a machine without a desktop. It reports whether it tried.
func openBrowser(url string) bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" || os.Getenv("TUNNELCOVE_NO_BROWSER") != "" {
		return false
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return false
		}
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start() == nil
}

// interactive reports whether stdin and stdout are a terminal.
func interactive() bool {
	for _, f := range []*os.File{os.Stdin, os.Stdout} {
		fi, err := f.Stat()
		if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return false
		}
	}
	return true
}

// Package proto defines the handshake exchanged between the tunnelcove client and
// server before the connection is turned into a multiplexed yamux session.
package proto

import (
	"encoding/json"
	"fmt"
	"io"
)

// ConnectPath is the HTTP path the client upgrades to open a tunnel.
const ConnectPath = "/_tunnelcove/connect"

// UpgradeProtocol is the value of the Upgrade header used for the control connection.
const UpgradeProtocol = "tunnelcove/1"

// HealthPath answers "ok <tunnels>" on the control host.
const HealthPath = "/_tunnelcove/healthz"

// Hello is sent by the client right after the HTTP upgrade.
type Hello struct {
	Token     string `json:"token,omitempty"`
	Subdomain string `json:"subdomain,omitempty"` // requested subdomain, empty for random
	Hostname  string `json:"hostname,omitempty"`  // verified custom domain to serve on
	Version   string `json:"version"`
}

// Welcome is the server's answer to Hello.
type Welcome struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	ID    string `json:"id,omitempty"`
	URL   string `json:"url,omitempty"`
	Host  string `json:"host,omitempty"`
	// Notice is a line the client shows the user, e.g. a plan limit.
	Notice string `json:"notice,omitempty"`
	// ExpiresIn is how long the server keeps this tunnel open, in seconds
	// (0 = no limit). The client reconnects after it.
	ExpiresIn int `json:"expires_in,omitempty"`
}

// Write encodes v as a single JSON line.
func Write(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.Write(b)
	return err
}

// Read decodes a single JSON line into v without reading past the newline,
// so the remainder of the stream can be handed to yamux untouched.
func Read(r io.Reader, v any) error {
	var buf []byte
	one := make([]byte, 1)
	for {
		if _, err := io.ReadFull(r, one); err != nil {
			return err
		}
		if one[0] == '\n' {
			break
		}
		buf = append(buf, one[0])
		if len(buf) > 64*1024 {
			return fmt.Errorf("handshake message too large")
		}
	}
	return json.Unmarshal(buf, v)
}

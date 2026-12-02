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

// Hello is sent by the client right after the HTTP upgrade.
type Hello struct {
	Token     string `json:"token,omitempty"`
	Subdomain string `json:"subdomain,omitempty"` // requested subdomain, empty for random
	Version   string `json:"version"`
}

// Welcome is the server's answer to Hello.
type Welcome struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	URL   string `json:"url,omitempty"`
	Host  string `json:"host,omitempty"`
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

// Package serviceproto is the local protocol between the GUI and the
// privileged helper service on Windows and macOS. The service listens on a
// named pipe (Windows) or a root-owned Unix socket (macOS), authenticates both
// ends with a token-based challenge-response, and only then accepts a job
// carrying the profile and credentials.
package serviceproto

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

const (
	// ListenAddr is the default loopback address used on Linux (and for
	// backwards-compatible configs). Windows uses a named pipe and macOS a
	// Unix socket; the address is ignored there.
	ListenAddr = "127.0.0.1:51940"
	// MaxJobBytes bounds a job/config sent to the service.
	MaxJobBytes = 8 << 20
)

// Job starts one OpenVPN session. The token is no longer part of the job:
// the connection is authenticated by the mutual handshake in handshake.go.
type Job struct {
	Config             string   `json:"config"`
	Username           string   `json:"username,omitempty"`
	Password           string   `json:"password,omitempty"`
	PrivateKeyPassword string   `json:"privateKeyPassword,omitempty"`
	Response           string   `json:"response,omitempty"`
	ManagementAddr     string   `json:"managementAddr"`
	ManagementPassword string   `json:"managementPassword"`
	RequireDNS         bool     `json:"requireDns"`
	FallbackDNS        []string `json:"fallbackDns,omitempty"`
	KillSwitch         bool     `json:"killSwitch,omitempty"`
	PerAppMode         string   `json:"perAppMode,omitempty"`
	PerAppExecutables  []string `json:"perAppExecutables,omitempty"`
	Verb               int      `json:"verb,omitempty"`
	StaticChallenge    bool     `json:"staticChallenge,omitempty"`
}

// Message is a service-to-GUI event.
type Message struct {
	Type     string `json:"type"` // "log", "exit", "error"
	Line     string `json:"line,omitempty"`
	Error    string `json:"error,omitempty"`
	Tail     string `json:"tail,omitempty"`
	ExitCode int    `json:"exitCode,omitempty"`
}

// Config is the endpoint/token file. The root-owned copy is used by the
// service; the per-user copy is used by the GUI. UserSID is the installing
// user's SID on Windows and is used for the named pipe DACL; UserUID is the
// installing user's uid on macOS and is used for the peer-credential check.
type Config struct {
	Addr    string `json:"addr"`
	Token   string `json:"token"`
	UserSID string `json:"userSid,omitempty"`
	UserUID int    `json:"userUid,omitempty"`
	// Endpoint overrides the platform endpoint for tests only. It is never
	// read from JSON (production always uses the named pipe / root Unix
	// socket / loopback TCP address).
	Endpoint string `json:"-"`
}

// NewToken returns a 256-bit random token.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Validate checks a config before it is written or used.
func (c Config) Validate() error {
	if strings.TrimSpace(c.Token) == "" {
		return errors.New("service token is empty")
	}
	if len(c.Token) < 32 {
		return errors.New("service token is too short")
	}
	host, _, err := net.SplitHostPort(c.Addr)
	if err != nil {
		return fmt.Errorf("invalid service address: %w", err)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return errors.New("service must bind to loopback")
	}
	if c.UserSID != "" {
		if len(c.UserSID) > 184 || !strings.HasPrefix(c.UserSID, "S-") {
			return errors.New("invalid user SID")
		}
		for _, r := range c.UserSID {
			if (r < '0' || r > '9') && r != '-' && r != 'S' {
				return errors.New("invalid user SID")
			}
		}
	}
	if c.UserUID < 0 {
		return errors.New("invalid user uid")
	}
	return nil
}

// UserPath is the per-user endpoint/token file read by the GUI. Tests and
// portable installs may override it with OPENVPN_DESKTOP_USER_CONFIG.
func UserPath() (string, error) {
	if p := os.Getenv("OPENVPN_DESKTOP_USER_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "openvpn-desktop", "service.json"), nil
}

// SystemPath is the root-owned service config path. Tests and portable
// installs may override it with OPENVPN_DESKTOP_SYSTEM_CONFIG.
func SystemPath() (string, error) {
	if p := os.Getenv("OPENVPN_DESKTOP_SYSTEM_CONFIG"); p != "" {
		return p, nil
	}
	return defaultSystemPath()
}

// Dial connects to the helper service, runs the mutual challenge-response
// handshake, and returns an authenticated connection. It is the single client
// entry point for the service protocol.
func Dial(ctx context.Context, cfg Config) (net.Conn, error) {
	token := strings.TrimSpace(cfg.Token)
	if token == "" {
		return nil, errors.New("service token is empty")
	}
	conn, err := dialTransport(ctx, cfg)
	if err != nil {
		return nil, err
	}
	if err := ClientHandshake(conn, token); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

// Load reads a config file and rejects insecure permissions.
func Load(path string) (Config, error) {
	data, err := readConfigFile(path)
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, err
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Save writes a config atomically with mode 0600. Every parent component is
// checked for symlinks/reparse points so a user-controlled directory cannot
// redirect a privileged write.
func Save(path string, c Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := mkdirSecure(dir); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, name, err := createTempSecure(dir, ".service-")
	if err != nil {
		return err
	}
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := checkTargetPath(path); err != nil {
		return err
	}
	return renameSecure(name, path)
}

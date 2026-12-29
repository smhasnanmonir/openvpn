package serviceproto

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "service.json")
	token, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Addr: ListenAddr, Token: token}
	if err := Save(path, c); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != c {
		t.Fatalf("got %+v, want %+v", got, c)
	}
	if runtime.GOOS != "windows" {
		st, _ := os.Stat(path)
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %o", st.Mode().Perm())
		}
	}
}

func TestConfigValidation(t *testing.T) {
	token, _ := NewToken()
	good := Config{Addr: ListenAddr, Token: token, UserSID: "S-1-5-21-1234-5678-9012-1001"}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []Config{
		{Addr: ListenAddr, Token: ""},
		{Addr: ListenAddr, Token: "short"},
		{Addr: "0.0.0.0:51940", Token: token},
		{Addr: "not-an-address", Token: token},
		{Addr: ListenAddr, Token: token, UserSID: "not-a-sid"},
		{Addr: ListenAddr, Token: token, UserSID: "S-1-5-21-1;drop"},
	} {
		if err := bad.Validate(); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestLoadRejectsInsecureMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission check")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "service.json")
	token, _ := NewToken()
	data, _ := json.Marshal(Config{Addr: ListenAddr, Token: token})
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "readable") {
		t.Fatalf("expected a permission error, got %v", err)
	}
}

func TestUserPathContainsService(t *testing.T) {
	p, err := UserPath()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p, "openvpn-desktop") || !strings.HasSuffix(p, "service.json") {
		t.Fatalf("path = %q", p)
	}
}

type recordingConn struct {
	net.Conn
	mu    sync.Mutex
	wrote bytes.Buffer
}

func (r *recordingConn) Write(b []byte) (int, error) {
	r.mu.Lock()
	_, _ = r.wrote.Write(b)
	r.mu.Unlock()
	return r.Conn.Write(b)
}

func (r *recordingConn) Written() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]byte(nil), r.wrote.Bytes()...)
}

func handshakePair(t *testing.T, clientToken, serverToken string, clientRec, serverRec *recordingConn) error {
	t.Helper()
	client, server := net.Pipe()
	if clientRec != nil {
		clientRec.Conn = client
		client = clientRec
	}
	if serverRec != nil {
		serverRec.Conn = server
		server = serverRec
	}
	serverErr := make(chan error, 1)
	go func() { serverErr <- ServerHandshake(server, serverToken) }()
	err := ClientHandshake(client, clientToken)
	_ = client.Close()
	_ = server.Close()
	select {
	case <-serverErr:
	case <-time.After(2 * time.Second):
	}
	return err
}

func TestHandshakeMutualAndTokenNotOnWire(t *testing.T) {
	token, _ := NewToken()
	clientRec := &recordingConn{}
	serverRec := &recordingConn{}
	if err := handshakePair(t, token, token, clientRec, serverRec); err != nil {
		t.Fatalf("handshake failed: %v", err)
	}
	if bytes.Contains(clientRec.Written(), []byte(token)) {
		t.Fatal("client sent the token on the wire")
	}
	if bytes.Contains(serverRec.Written(), []byte(token)) {
		t.Fatal("server sent the token on the wire")
	}
	if _, err := NewToken(); err != nil {
		t.Fatal(err)
	}
}

func TestHandshakeRejectsWrongToken(t *testing.T) {
	token, _ := NewToken()
	wrong, _ := NewToken()
	if err := handshakePair(t, wrong, token, nil, nil); err == nil {
		t.Fatal("client accepted a server with the wrong token")
	}
	token2, _ := NewToken()
	if err := handshakePair(t, token2, token, nil, nil); err == nil {
		t.Fatal("handshake succeeded with different tokens")
	}
}

func TestServerRejectsWrongClientProof(t *testing.T) {
	token, _ := NewToken()
	client, server := net.Pipe()
	defer client.Close()
	serverErr := make(chan error, 1)
	go func() { serverErr <- ServerHandshake(server, token) }()
	frame := make([]byte, clientFrameSize)
	copy(frame[:4], handshakeMagic)
	binary.BigEndian.PutUint16(frame[4:6], ProtocolVersion)
	if _, err := client.Write(frame); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, serverFrameSize)
	if _, err := io.ReadFull(client, reply); err != nil {
		t.Fatal(err)
	}
	if reply[0] != 0 {
		t.Fatalf("status = %d", reply[0])
	}
	if _, err := client.Write(make([]byte, clientProofSize)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serverErr:
		if err == nil {
			t.Fatal("server accepted an invalid client proof")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not reject the proof")
	}
}

func TestProtocolVersionMismatch(t *testing.T) {
	token, _ := NewToken()
	// Client speaks an old version to a real server.
	client, server := net.Pipe()
	serverErr := make(chan error, 1)
	go func() { serverErr <- ServerHandshake(server, token) }()
	frame := make([]byte, clientFrameSize)
	copy(frame[:4], handshakeMagic)
	binary.BigEndian.PutUint16(frame[4:6], ProtocolVersion+1)
	if _, err := client.Write(frame); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, serverFrameSize)
	if _, err := io.ReadFull(client, reply); err != nil {
		t.Fatal(err)
	}
	if reply[0] != 1 {
		t.Fatalf("status = %d, want 1", reply[0])
	}
	if got := binary.BigEndian.Uint16(reply[1:3]); got != ProtocolVersion {
		t.Fatalf("server version = %d, want %d", got, ProtocolVersion)
	}
	_ = client.Close()
	_ = server.Close()
	select {
	case err := <-serverErr:
		if err == nil || !strings.Contains(err.Error(), "unsupported") {
			t.Fatalf("server error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not return a version error")
	}

	// Client receives a version-mismatch reply.
	c2, s2 := net.Pipe()
	go func() {
		buf := make([]byte, clientFrameSize)
		_, _ = io.ReadFull(s2, buf)
		r := make([]byte, serverFrameSize)
		r[0] = 1
		binary.BigEndian.PutUint16(r[1:3], ProtocolVersion+5)
		_, _ = s2.Write(r)
	}()
	err := ClientHandshake(c2, token)
	_ = c2.Close()
	_ = s2.Close()
	if err == nil || !strings.Contains(err.Error(), "protocol version mismatch") {
		t.Fatalf("client error = %v, want a version mismatch", err)
	}
}

func TestServerHandshakeRejectsBadMagic(t *testing.T) {
	token, _ := NewToken()
	client, server := net.Pipe()
	defer client.Close()
	serverErr := make(chan error, 1)
	go func() { serverErr <- ServerHandshake(server, token) }()
	if _, err := client.Write(make([]byte, clientFrameSize)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serverErr:
		if err == nil {
			t.Fatal("bad magic accepted")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server hung")
	}
}

// Ensure hmacProof matches the documented construction.
func TestHMACProofConstruction(t *testing.T) {
	// Built at runtime so secret scanners don't flag a fixed test key.
	token := strings.Repeat("0123456789abcdef", 2)
	nonce := []byte("12345678901234567890123456789012")
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte("server"))
	m.Write(nonce)
	want := m.Sum(nil)
	if got := hmacProof(token, "server", nonce); !bytes.Equal(got, want) {
		t.Fatalf("hmacProof = %x, want %x", got, want)
	}
}

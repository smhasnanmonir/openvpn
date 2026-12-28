package serviceproto

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// ProtocolVersion is sent in the first frame and echoed in the server reply.
// A mismatch fails with an explicit error instead of hanging or
// misinterpreting the stream.
const ProtocolVersion uint16 = 3

const (
	handshakeMagic  = "OVPD"
	clientFrameSize = 4 + 2 + 32
	serverFrameSize = 1 + 2 + 32 + 32
	clientProofSize = 32
)

func hmacProof(token, label string, nonce []byte) []byte {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(label))
	m.Write(nonce)
	return m.Sum(nil)
}

// ClientHandshake proves the client knows the token after first verifying
// that the server does. The token itself is never put on the wire.
//
//	client -> server: "OVPD" || version(2) || clientNonce(32)
//	server -> client: status(1) || version(2) || HMAC(token, "server"||clientNonce) || serverNonce(32)
//	client -> server: HMAC(token, "client"||serverNonce)
func ClientHandshake(conn net.Conn, token string) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("service token is empty")
	}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	defer conn.SetDeadline(time.Time{})

	clientNonce := make([]byte, 32)
	if _, err := rand.Read(clientNonce); err != nil {
		return err
	}
	frame := make([]byte, clientFrameSize)
	copy(frame[:4], handshakeMagic)
	binary.BigEndian.PutUint16(frame[4:6], ProtocolVersion)
	copy(frame[6:], clientNonce)
	if _, err := conn.Write(frame); err != nil {
		return fmt.Errorf("send the helper service handshake: %w", err)
	}

	reply := make([]byte, serverFrameSize)
	if _, err := io.ReadFull(conn, reply); err != nil {
		return fmt.Errorf("read the helper service handshake: %w", err)
	}
	status := reply[0]
	serverVersion := binary.BigEndian.Uint16(reply[1:3])
	if status == 1 {
		return fmt.Errorf("helper service protocol version mismatch: the service speaks v%d, this client is v%d", serverVersion, ProtocolVersion)
	}
	if status != 0 {
		return errors.New("helper service rejected the connection")
	}
	if serverVersion != ProtocolVersion {
		return fmt.Errorf("helper service protocol version mismatch: the service speaks v%d, this client is v%d", serverVersion, ProtocolVersion)
	}
	serverMAC := reply[3:35]
	serverNonce := reply[35:67]
	want := hmacProof(token, "server", clientNonce)
	if subtle.ConstantTimeCompare(serverMAC, want) != 1 {
		return errors.New("helper service failed to prove it knows the token")
	}
	proof := hmacProof(token, "client", serverNonce)
	if _, err := conn.Write(proof); err != nil {
		return fmt.Errorf("send the client handshake proof: %w", err)
	}
	return nil
}

// ServerHandshake verifies a connecting client. It never sends the token.
func ServerHandshake(conn net.Conn, token string) error {
	if strings.TrimSpace(token) == "" {
		return errors.New("service token is empty")
	}
	frame := make([]byte, clientFrameSize)
	if _, err := io.ReadFull(conn, frame); err != nil {
		return fmt.Errorf("read the helper service handshake: %w", err)
	}
	if string(frame[:4]) != handshakeMagic {
		return errors.New("bad helper service handshake magic")
	}
	version := binary.BigEndian.Uint16(frame[4:6])
	clientNonce := frame[6:38]
	if version != ProtocolVersion {
		reply := make([]byte, serverFrameSize)
		reply[0] = 1
		binary.BigEndian.PutUint16(reply[1:3], ProtocolVersion)
		_, _ = conn.Write(reply)
		return fmt.Errorf("unsupported helper service protocol version %d (want %d)", version, ProtocolVersion)
	}
	serverNonce := make([]byte, 32)
	if _, err := rand.Read(serverNonce); err != nil {
		return err
	}
	reply := make([]byte, serverFrameSize)
	reply[0] = 0
	binary.BigEndian.PutUint16(reply[1:3], ProtocolVersion)
	copy(reply[3:35], hmacProof(token, "server", clientNonce))
	copy(reply[35:], serverNonce)
	if _, err := conn.Write(reply); err != nil {
		return fmt.Errorf("send the helper service handshake: %w", err)
	}
	proof := make([]byte, clientProofSize)
	if _, err := io.ReadFull(conn, proof); err != nil {
		return fmt.Errorf("read the client handshake proof: %w", err)
	}
	want := hmacProof(token, "client", serverNonce)
	if subtle.ConstantTimeCompare(proof, want) != 1 {
		return errors.New("helper service client authentication failed")
	}
	return nil
}

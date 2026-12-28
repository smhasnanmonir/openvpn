package ovpn

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/model"
)

func TestParseManagementState(t *testing.T) {
	ev, ok := ParseManagementLine(">STATE:1712345678,CONNECTED,SUCCESS,10.8.0.2,203.0.113.5,1194,1194,tun0")
	if !ok || ev.Kind != "state" {
		t.Fatalf("not parsed: %+v", ev)
	}
	if ev.State != "CONNECTED" || ev.LocalIP != "10.8.0.2" || ev.RemoteIP != "203.0.113.5" ||
		ev.RemotePort != "1194" || ev.TunName != "tun0" {
		t.Fatalf("unexpected state event %+v", ev)
	}
	ev, ok = ParseManagementLine(">STATE:1,RECONNECTING,ping-restart,10.8.0.2,,,,,")
	if !ok || ev.State != "RECONNECTING" || ev.Description != "ping-restart" {
		t.Fatalf("reconnecting parse: %+v", ev)
	}
	// The one-shot `state` command response is a bare CSV line.
	ev, ok = ParseManagementLine("1794865860,CONNECTED,SUCCESS,10.8.0.2,192.168.123.1,1194,,")
	if !ok || ev.State != "CONNECTED" || ev.LocalIP != "10.8.0.2" || ev.RemoteIP != "192.168.123.1" {
		t.Fatalf("bare state parse: %+v (ok=%v)", ev, ok)
	}
	if _, ok := ParseManagementLine("END"); ok {
		t.Fatal("END should not parse")
	}
	if _, ok := ParseManagementLine("SUCCESS: real-time state notification set to ON"); ok {
		t.Fatal("a SUCCESS line should not parse")
	}
}

func TestParseManagementBytecountAndLog(t *testing.T) {
	ev, ok := ParseManagementLine(">BYTECOUNT:1234,5678")
	if !ok || ev.BytesIn != 1234 || ev.BytesOut != 5678 {
		t.Fatalf("bytecount parse: %+v", ev)
	}
	ev, ok = ParseManagementLine(">LOG:1712345678,E,TLS Error: certificate verify failed")
	if !ok || ev.LogLevel != model.LogError || !strings.Contains(ev.Message, "TLS Error") {
		t.Fatalf("log parse: %+v", ev)
	}
	ev, _ = ParseManagementLine(">LOG:1,W,warning here")
	if ev.LogLevel != model.LogWarn {
		t.Fatalf("warn flag parse: %+v", ev)
	}
	if _, ok := ParseManagementLine("SUCCESS: state on"); ok {
		t.Fatal("non-notification line should not parse")
	}
}

func TestStateMapping(t *testing.T) {
	cases := map[string]model.VPNState{
		"CONNECTED":    model.StateConnected,
		"RECONNECTING": model.StateReconnecting,
		"EXITING":      model.StateDisconnecting,
		"CONNECTING":   model.StateConnecting,
		"RESOLVE":      model.StateConnecting,
		"ASSIGN_IP":    model.StateConnecting,
	}
	for in, want := range cases {
		got, ok := stateFromManagement(in, "")
		if !ok || got != want {
			t.Fatalf("stateFromManagement(%q) = %q,%v; want %q", in, got, ok, want)
		}
	}
	if _, ok := stateFromManagement("UNKNOWN", ""); ok {
		t.Fatal("unknown state should not map")
	}
	if got, _ := stateFromManagement("EXITING", "AUTH_FAILED"); got != model.StateAuthFailed {
		t.Fatalf("auth failure = %q", got)
	}
}

func TestRetryPolicy(t *testing.T) {
	p := DefaultRetryPolicy()
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, 60 * time.Second, 60 * time.Second}
	for i, w := range want {
		if got := p.BaseDelay(i + 1); got != w {
			t.Fatalf("BaseDelay(%d) = %v, want %v", i+1, got, w)
		}
	}
	for attempt := 1; attempt <= 6; attempt++ {
		base := p.BaseDelay(attempt)
		got := p.Delay(attempt, nil)
		if got < base/2 || got > base {
			t.Fatalf("Delay(%d) = %v outside [%v,%v]", attempt, got, base/2, base)
		}
	}
	if !p.ShouldGiveUp(6) || p.ShouldGiveUp(5) {
		t.Fatal("retry budget boundary is wrong")
	}
}

func TestCredentialsFileAlwaysPlain(t *testing.T) {
	got := credentialsFile(model.Credentials{Username: "user", Password: "pass", Response: "123456"}, true)
	lines := strings.Split(got, "\n")
	if len(lines) < 3 || lines[0] != "user" || lines[1] != "pass" {
		t.Fatalf("unexpected credentials file %q", got)
	}
	if strings.Contains(got, "SCRV1:") {
		t.Fatalf("credentials file must not wrap SCRV1: %q", got)
	}
}

func TestClassifyLog(t *testing.T) {
	if classifyLog("TLS Error: certificate verify failed") != model.LogError {
		t.Fatal("TLS error should be an error")
	}
	if classifyLog("WARNING: compression enabled") != model.LogWarn {
		t.Fatal("warning should be a warning")
	}
	if classifyLog("OpenVPN 2.7.0 started") != model.LogInfo {
		t.Fatal("start line should be info")
	}
}

func TestManagementStaticChallengeResponse(t *testing.T) {
	cases := []struct {
		name   string
		flags  int
		expect string
	}{
		{"scrv1", 0, "SCRV1:" + base64.StdEncoding.EncodeToString([]byte("pass")) + ":" + base64.StdEncoding.EncodeToString([]byte("654321"))},
		{"concat", 2, "pass654321"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			got := make(chan []string, 1)
			go func() {
				defer server.Close()
				r := bufio.NewReader(server)
				for i := 0; i < 3; i++ {
					if _, err := r.ReadString('\n'); err != nil {
						return
					}
				}
				_, _ = server.Write([]byte("SUCCESS: state on\nSUCCESS: bytecount interval changed\nEND\n"))
				_, _ = server.Write([]byte(fmt.Sprintf(">PASSWORD:Need 'Auth' username/password SC:%d,Enter token\n", tc.flags)))
				var lines []string
				for i := 0; i < 2; i++ {
					l, err := r.ReadString('\n')
					if err != nil {
						return
					}
					lines = append(lines, strings.TrimSpace(l))
				}
				_, _ = server.Write([]byte("SUCCESS: 'Auth' username entered, but not yet verified\nSUCCESS: 'Auth' password entered, but not yet verified\n"))
				got <- lines
			}()
			c, err := newManagementClient(client, "", AuthCredentials{Username: "user", Password: "pass", Response: "654321"})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			select {
			case lines := <-got:
				if len(lines) != 2 {
					t.Fatalf("lines = %v", lines)
				}
				if lines[0] != `username "Auth" "user"` {
					t.Fatalf("username line = %q", lines[0])
				}
				wantPass := `password "Auth" "` + tc.expect + `"`
				if lines[1] != wantPass {
					t.Fatalf("password line = %q, want %q", lines[1], wantPass)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for management password response")
			}
		})
	}
}

func TestManagementStaticChallengeReplayRejected(t *testing.T) {
	client, server := net.Pipe()
	got := make(chan []string, 1)
	go func() {
		defer server.Close()
		r := bufio.NewReader(server)
		for i := 0; i < 3; i++ {
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
		}
		_, _ = server.Write([]byte("SUCCESS: state on\nSUCCESS: bytecount interval changed\nEND\n"))
		prompt := ">PASSWORD:Need 'Auth' username/password SC:0,Enter token\n"
		_, _ = server.Write([]byte(prompt))
		var lines []string
		for i := 0; i < 2; i++ {
			l, err := r.ReadString('\n')
			if err != nil {
				return
			}
			lines = append(lines, strings.TrimSpace(l))
		}
		_, _ = server.Write([]byte(prompt))
		// The second SC prompt must produce only SIGTERM, never credentials.
		_ = server.SetReadDeadline(time.Now().Add(3 * time.Second))
		l, err := r.ReadString('\n')
		if err != nil {
			return
		}
		lines = append(lines, strings.TrimSpace(l))
		// Verify no username/password follows.
		_ = server.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
		if extra, err := r.ReadString('\n'); err == nil {
			lines = append(lines, strings.TrimSpace(extra))
		}
		got <- lines
	}()
	c, err := newManagementClient(client, "", AuthCredentials{Username: "user", Password: "pass", Response: "654321"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case lines := <-got:
		if len(lines) != 3 {
			t.Fatalf("second prompt replayed credentials: %v", lines)
		}
		if lines[0] != `username "Auth" "user"` || !strings.HasPrefix(lines[1], `password "Auth" "SCRV1:`) {
			t.Fatalf("first response = %v", lines)
		}
		if lines[2] != "signal SIGTERM" {
			t.Fatalf("second prompt response = %q, want signal SIGTERM", lines[2])
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for replay handling")
	}
	// The replay event must surface the auth-failure message for the session.
	deadline := time.After(2 * time.Second)
	for {
		select {
		case ev, ok := <-c.Events():
			if !ok {
				t.Fatal("event stream closed without an auth-failed event")
			}
			if ev.Kind == "auth-failed" {
				if ev.Message != "The one-time code was already used; reconnect and enter a new code" {
					t.Fatalf("message = %q", ev.Message)
				}
				return
			}
		case <-deadline:
			t.Fatal("timed out waiting for the auth-failed event")
		}
	}
}

func TestManagementRejectsNewlineCredentials(t *testing.T) {
	cases := []struct {
		name string
		auth AuthCredentials
	}{
		{"username-newline", AuthCredentials{Username: "user\nsignal SIGTERM", Password: "pass"}},
		{"password-newline", AuthCredentials{Username: "user", Password: "pass\rsignal SIGTERM"}},
		{"password-nul", AuthCredentials{Username: "user", Password: "pass\x00extra"}},
		{"concat-newline", AuthCredentials{Username: "user", Password: "pass", Response: "123\n456"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client, server := net.Pipe()
			got := make(chan error, 1)
			go func() {
				defer server.Close()
				r := bufio.NewReader(server)
				for i := 0; i < 3; i++ {
					if _, err := r.ReadString('\n'); err != nil {
						got <- nil
						return
					}
				}
				_, _ = server.Write([]byte("SUCCESS: state on\nSUCCESS: bytecount interval changed\nEND\n"))
				if tc.name == "concat-newline" {
					_, _ = server.Write([]byte(">PASSWORD:Need 'Auth' username/password SC:2,Enter token\n"))
				} else {
					_, _ = server.Write([]byte(">PASSWORD:Need 'Auth' username/password\n"))
				}
				_ = server.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
				if line, err := r.ReadString('\n'); err == nil {
					got <- fmt.Errorf("credentials were sent: %q", strings.TrimSpace(line))
					return
				}
				got <- nil
			}()
			c, err := newManagementClient(client, "", tc.auth)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			select {
			case err := <-got:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for the management prompt")
			}
			deadline := time.After(2 * time.Second)
			for {
				select {
				case ev, ok := <-c.Events():
					if !ok {
						t.Fatal("event stream closed without an error event")
					}
					if ev.Kind == "error" {
						if !strings.Contains(ev.Message, "newline or NUL") {
							t.Fatalf("unexpected error message %q", ev.Message)
						}
						return
					}
				case <-deadline:
					t.Fatal("timed out waiting for an error event")
				}
			}
		})
	}
}

func TestManagementRepeatsNonChallengePrompt(t *testing.T) {
	client, server := net.Pipe()
	got := make(chan []string, 1)
	go func() {
		defer server.Close()
		r := bufio.NewReader(server)
		for i := 0; i < 3; i++ {
			if _, err := r.ReadString('\n'); err != nil {
				return
			}
		}
		_, _ = server.Write([]byte("SUCCESS: state on\nSUCCESS: bytecount interval changed\nEND\n"))
		prompt := ">PASSWORD:Need 'Auth' username/password\n"
		var lines []string
		for round := 0; round < 2; round++ {
			_, _ = server.Write([]byte(prompt))
			for i := 0; i < 2; i++ {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				lines = append(lines, strings.TrimSpace(l))
			}
		}
		got <- lines
	}()
	c, err := newManagementClient(client, "", AuthCredentials{Username: "user", Password: "pass"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	select {
	case lines := <-got:
		if len(lines) != 4 {
			t.Fatalf("got %d lines, want 4: %v", len(lines), lines)
		}
		for i := 0; i < 4; i += 2 {
			if lines[i] != `username "Auth" "user"` || lines[i+1] != `password "Auth" "pass"` {
				t.Fatalf("round %d = %v", i/2, lines[i:i+2])
			}
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for repeated prompt responses")
	}
}

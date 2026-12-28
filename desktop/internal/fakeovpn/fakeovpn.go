// Package fakeovpn is a test-only fake of the privileged helper / OpenVPN
// process and its management interface. Tests re-exec themselves as the helper
// (os.Args[0] with "run" as the first argument) and call Main.
package fakeovpn

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Main runs the fake helper/OpenVPN process. Environment variables:
//
//	FAKE_HELPER_MODE             stop (default), exit, connected-exit,
//	                             ignore-sigterm, ignore-all, no-management
//	FAKE_HELPER_LOG              "line1|line2" printed to stdout at startup
//	FAKE_HELPER_EXIT_DELAY_MS    delay before exit modes exit (default 600)
//	FAKE_HELPER_RECORD           file to append one "launch" line per start
//	FAKE_HELPER_REQUIRE_STDIN_FLAG  "1" requires --exit-on-stdin-eof
//	FAKE_HELPER_PIDFILE          file to write the process id into
func Main(args []string) int {
	mode := os.Getenv("FAKE_HELPER_MODE")
	if mode == "" {
		mode = "stop"
	}
	mgmtAddr, mgmtPassFile, credsFile := "", "", ""
	hasStdinFlag := false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--exit-on-stdin-eof":
			hasStdinFlag = true
		case "--management":
			if i+1 < len(args) {
				mgmtAddr = args[i+1]
				i++
			}
		case "--management-password-file":
			if i+1 < len(args) {
				mgmtPassFile = args[i+1]
				i++
			}
		case "--credentials":
			if i+1 < len(args) {
				credsFile = args[i+1]
				i++
			}
		case "--config", "--key-password-file", "--require-dns", "--kill-switch",
			"--verb", "--fallback-dns", "--per-app-mode", "--per-app-exec":
			if i+1 < len(args) {
				i++
			}
		}
	}
	if os.Getenv("FAKE_HELPER_OLD") == "1" && hasStdinFlag {
		fmt.Fprintln(os.Stderr, `fake helper: unknown option "--exit-on-stdin-eof"`)
		return 2
	}
	if os.Getenv("FAKE_HELPER_REQUIRE_STDIN_FLAG") == "1" && !hasStdinFlag {
		fmt.Fprintln(os.Stderr, "fake helper: missing --exit-on-stdin-eof")
		return 3
	}
	if mgmtAddr == "" || mgmtPassFile == "" {
		fmt.Fprintln(os.Stderr, "fake helper: --config is required")
		return 2
	}
	if lockPath := os.Getenv("FAKE_HELPER_LOCKFILE"); lockPath != "" {
		f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			if marker := os.Getenv("FAKE_HELPER_OVERLAP_MARKER"); marker != "" {
				_ = os.WriteFile(marker, []byte("overlap\n"), 0o600)
			}
			fmt.Fprintln(os.Stderr, "fake helper: another session is already running")
			return 9
		}
		_ = f.Close()
		defer os.Remove(lockPath)
	}
	if record := os.Getenv("FAKE_HELPER_RECORD"); record != "" {
		creds := ""
		if credsFile != "" {
			if data, err := os.ReadFile(credsFile); err == nil {
				creds = strings.ReplaceAll(strings.TrimRight(string(data), "\r\n"), "\n", ":")
			}
		}
		launch := "launch " + creds + " | " + strings.Join(args, " ") + "\n"
		if f, err := os.OpenFile(record, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			_, _ = f.WriteString(launch)
			_ = f.Close()
		}
	}
	if pidFile := os.Getenv("FAKE_HELPER_PIDFILE"); pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o600)
	}
	if logEnv := os.Getenv("FAKE_HELPER_LOG"); logEnv != "" {
		for _, line := range strings.Split(logEnv, "|") {
			if line != "" {
				fmt.Println(line)
			}
		}
	}

	exitCh := make(chan struct{})
	var exitOnce sync.Once
	exit := func() { exitOnce.Do(func() { close(exitCh) }) }

	if hasStdinFlag && mode != "ignore-all" {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			exit()
		}()
	}
	if mode == "no-management" {
		select {
		case <-exitCh:
		case <-time.After(30 * time.Second):
		}
		return 0
	}

	raw, err := os.ReadFile(mgmtPassFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake helper: read management password:", err)
		return 1
	}
	password := strings.TrimRight(string(raw), "\r\n")
	ln, err := net.Listen("tcp", mgmtAddr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake helper: listen:", err)
		return 1
	}
	defer ln.Close()
	mgmtLog := os.Getenv("FAKE_HELPER_MGMT_LOG")
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handleMgmt(c, password, mode, mgmtLog, exit)
		}
	}()

	if mode == "exit" || mode == "connected-exit" {
		delay := 600 * time.Millisecond
		if ms, err := strconv.Atoi(os.Getenv("FAKE_HELPER_EXIT_DELAY_MS")); err == nil && ms >= 0 {
			delay = time.Duration(ms) * time.Millisecond
		}
		time.AfterFunc(delay, exit)
	}
	<-exitCh
	// Let the management reply flush before the process exits.
	time.Sleep(20 * time.Millisecond)
	return 0
}

func handleMgmt(conn net.Conn, password, mode, mgmtLog string, exit func()) {
	defer conn.Close()
	reader := bufio.NewReader(conn)
	_, _ = conn.Write([]byte("ENTER PASSWORD:"))
	line, err := reader.ReadString('\n')
	if err != nil {
		return
	}
	if strings.TrimSpace(line) != password {
		_, _ = conn.Write([]byte("ERROR: bad password\n"))
		return
	}
	_, _ = conn.Write([]byte("SUCCESS: password is correct\n"))
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		cmd := strings.TrimSpace(line)
		switch {
		case cmd == "state on":
			_, _ = conn.Write([]byte("SUCCESS: real-time state notification set to ON\n"))
		case strings.HasPrefix(cmd, "bytecount"):
			_, _ = conn.Write([]byte("SUCCESS: bytecount interval changed\n"))
		case cmd == "state":
			if mgmtLog != "" {
				_, _ = conn.Write([]byte(">LOG:1700000000,E," + mgmtLog + "\n"))
			}
			if mode == "exit" {
				_, _ = conn.Write([]byte("END\n"))
			} else {
				_, _ = conn.Write([]byte(">STATE:1700000000,CONNECTED,SUCCESS,10.8.0.2,203.0.113.5,1194,1194,tun0\nEND\n"))
			}
		case strings.HasPrefix(cmd, "signal "):
			sig := strings.TrimSpace(strings.TrimPrefix(cmd, "signal "))
			_, _ = conn.Write([]byte("SUCCESS: signal " + sig + " thrown\n"))
			if sig == "SIGTERM" && mode != "ignore-sigterm" && mode != "ignore-all" {
				go func() {
					time.Sleep(10 * time.Millisecond)
					exit()
				}()
			}
		default:
			_, _ = conn.Write([]byte("ERROR: unknown command\n"))
		}
	}
}

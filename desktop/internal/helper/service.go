package helper

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/smhasnanmonir/openvpn/desktop/internal/security"
	"github.com/smhasnanmonir/openvpn/desktop/internal/serviceproto"
)

// maxServiceConnections caps concurrent (including unauthenticated)
// connections to the privileged service.
const maxServiceConnections = 8

// ServeContext runs the privileged helper service on the endpoint in the
// root-owned config file. It is used by the Windows service wrapper, the
// macOS launchd daemon, and `openvpn-desktop-helper serve`.
func ServeContext(ctx context.Context, configPath string) error {
	cfg, err := serviceproto.Load(configPath)
	if err != nil {
		return err
	}
	// Recover resolver state left by an earlier crash before accepting jobs.
	if err := ensureStateDir(); err == nil {
		restoreStaleDNS()
	}
	ln, err := serviceproto.Listen(cfg)
	if err != nil {
		return err
	}
	defer ln.Close()
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	sem := make(chan struct{}, maxServiceConnections)
	var wg sync.WaitGroup
	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				if !waitGroupTimeout(&wg, 15*time.Second) {
					return errors.New("timed out waiting for active helper jobs to stop")
				}
				return nil
			default:
				return err
			}
		}
		if err := checkServicePeer(conn, cfg); err != nil {
			_ = conn.Close()
			continue
		}
		select {
		case sem <- struct{}{}:
		default:
			// More than maxServiceConnections are already connected or
			// waiting to authenticate; drop the extra connection.
			_ = conn.Close()
			continue
		}
		wg.Add(1)
		go func(c net.Conn) {
			defer wg.Done()
			defer func() { <-sem }()
			handleServiceConn(ctx, c, cfg.Token)
		}(conn)
	}
}

func waitGroupTimeout(wg *sync.WaitGroup, timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

func handleServiceConn(ctx context.Context, conn net.Conn, token string) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := serviceproto.ServerHandshake(conn, token); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	dec := json.NewDecoder(io.LimitReader(conn, serviceproto.MaxJobBytes))
	var job serviceproto.Job
	if err := dec.Decode(&job); err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "error", Error: "invalid service job"})
		return
	}
	_ = conn.SetDeadline(time.Time{})
	runServiceJob(ctx, conn, dec, job)
}

func runServiceJob(ctx context.Context, conn net.Conn, dec *json.Decoder, job serviceproto.Job) {
	host, _, err := net.SplitHostPort(job.ManagementAddr)
	if err != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 2, Error: "management must bind to loopback"})
		return
	}
	if strings.TrimSpace(job.Config) == "" {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 2, Error: "empty configuration"})
		return
	}
	tempDir, err := secureTempDir()
	if err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	defer os.RemoveAll(tempDir)

	configPath := filepath.Join(tempDir, "profile.ovpn")
	if err := writeFile(configPath, []byte(job.Config), 0o600); err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	mgmtPass := filepath.Join(tempDir, "management.pass")
	if err := writeFile(mgmtPass, []byte(job.ManagementPassword+"\n"), 0o600); err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	args := []string{
		"run",
		"--exit-on-stdin-eof",
		"--config", configPath,
		"--management", job.ManagementAddr,
		"--management-password-file", mgmtPass,
		"--require-dns", boolFlag(job.RequireDNS),
		"--kill-switch", boolFlag(job.KillSwitch),
		"--verb", strconv.Itoa(max(job.Verb, 3)),
	}
	if len(job.FallbackDNS) > 0 {
		args = append(args, "--fallback-dns", strings.Join(job.FallbackDNS, ","))
	}
	if !job.StaticChallenge && (job.Username != "" || job.Password != "" || job.Response != "") {
		credsPath := filepath.Join(tempDir, "credentials")
		if err := writeFile(credsPath, []byte(serviceCredentials(job)), 0o600); err != nil {
			_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
			return
		}
		args = append(args, "--credentials", credsPath)
	}
	if job.PrivateKeyPassword != "" {
		keyPath := filepath.Join(tempDir, "key.pass")
		if err := writeFile(keyPath, []byte(job.PrivateKeyPassword+"\n"), 0o600); err != nil {
			_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
			return
		}
		args = append(args, "--key-password-file", keyPath)
	}
	if job.PerAppMode != "" && job.PerAppMode != "off" {
		args = append(args, "--per-app-mode", job.PerAppMode)
		for _, exe := range job.PerAppExecutables {
			args = append(args, "--per-app-exec", exe)
		}
	}

	self, err := os.Executable()
	if err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	cmd := exec.Command(self, args...)
	configureServiceChild(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	if err := cmd.Start(); err != nil {
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}
	if err := afterServiceChildStart(cmd); err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: 1, Error: err.Error()})
		return
	}

	var sendMu sync.Mutex
	var tailMu sync.Mutex
	var tail []string
	sendLog := func(line string) {
		if line == "" {
			return
		}
		clean := security.Sanitize(line)
		tailMu.Lock()
		tail = append(tail, clean)
		if len(tail) > 5 {
			tail = tail[len(tail)-5:]
		}
		tailMu.Unlock()
		sendMu.Lock()
		defer sendMu.Unlock()
		_ = sendService(conn, serviceproto.Message{Type: "log", Line: clean})
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go streamServiceOutput(stdout, sendLog, &wg)
	go streamServiceOutput(stderr, sendLog, &wg)

	childDone := make(chan struct{})
	waitCh := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		close(childDone)
		waitCh <- err
	}()

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	stopChild := func() {
		stopOnce.Do(func() {
			close(stopCh)
			_ = terminateServiceChild(cmd, stdin.Close, childDone)
		})
	}
	go func() {
		for {
			var m serviceproto.Message
			if err := dec.Decode(&m); err != nil {
				stopChild()
				return
			}
			if m.Type == "stop" {
				stopChild()
				return
			}
		}
	}()

	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		stopChild()
		waitErr = <-waitCh
	case <-stopCh:
		waitErr = <-waitCh
	}

	if !waitGroupTimeout(&wg, 5*time.Second) {
		// The child exited but a descendant kept its stdout/stderr pipe open.
		// Do not block the service; finish the job with what we have.
	}
	exitCode := 0
	errText := ""
	if waitErr != nil {
		exitCode = 1
		errText = waitErr.Error()
		if exit, ok := waitErr.(*exec.ExitError); ok {
			exitCode = exit.ExitCode()
		}
	}
	tailMu.Lock()
	tailText := strings.Join(tail, "\n")
	tailMu.Unlock()
	if exitCode == exitDNSRefused && tailText != "" {
		errText = tailText
	}
	_ = sendService(conn, serviceproto.Message{Type: "exit", ExitCode: exitCode, Error: errText, Tail: tailText})
}

func streamServiceOutput(r io.Reader, send func(string), wg *sync.WaitGroup) {
	defer wg.Done()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	for scanner.Scan() {
		send(scanner.Text())
	}
}

func sendService(conn net.Conn, m serviceproto.Message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err = conn.Write(data)
	return err
}

func serviceCredentials(job serviceproto.Job) string {
	// Static-challenge credentials are answered over the management interface,
	// not written to an auth file (the helper never wraps SCRV1 in a file).
	return job.Username + "\n" + job.Password + "\n"
}

func serveCommand(args []string) int {
	configPath := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--config":
			if i+1 < len(args) {
				configPath = args[i+1]
				i++
			}
		}
	}
	if configPath == "" {
		p, err := serviceproto.SystemPath()
		if err != nil {
			fmt.Fprintln(os.Stderr, "openvpn-desktop helper serve:", err)
			return 2
		}
		configPath = p
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 4)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sigCh)
	go func() {
		<-sigCh
		cancel()
	}()
	if err := ServeContext(ctx, configPath); err != nil {
		fmt.Fprintln(os.Stderr, "openvpn-desktop helper serve:", err)
		return 1
	}
	return 0
}

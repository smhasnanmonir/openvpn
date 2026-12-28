package ovpn

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// helperProbeTimeout bounds the helper capability probes.
var helperProbeTimeout = 2 * time.Second

// helperFeatureCache caches capability probes by helper path+modtime.
var helperFeatureCache = &sync.Map{}

// helperSupportsStdinEOF reports whether the installed helper accepts
// --exit-on-stdin-eof (P2). Older helpers reject it with "unknown option"; the
// GUI then runs them without a live stdin pipe so OpenVPN cannot block on a
// console password prompt.
func helperSupportsStdinEOF(ctx context.Context, h HelperInfo) bool {
	if h.Path == "" {
		return false
	}
	key := helperFeatureKey(h.Path)
	if v, ok := helperFeatureCache.Load(key); ok {
		return v.(bool)
	}
	ok := probeHelperStdinEOF(ctx, h.Path)
	helperFeatureCache.Store(key, ok)
	return ok
}

func helperFeatureKey(path string) string {
	if st, err := os.Stat(path); err == nil {
		return fmt.Sprintf("%s|%d|%d", path, st.ModTime().UnixNano(), st.Size())
	}
	return path
}

func probeHelperStdinEOF(ctx context.Context, path string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, helperProbeTimeout)
	defer cancel()
	// Probe the version command first for diagnostics. Version strings alone
	// cannot tell whether the flag is supported ("dev" vs a release number),
	// so also check parseRun's response to the flag itself.
	_, _ = exec.CommandContext(probeCtx, path, "version").CombinedOutput()
	if probeCtx.Err() != nil {
		return false
	}
	// Running `helper run --exit-on-stdin-eof` without --config reaches
	// parseRun before any privilege or file handling: old helpers say
	// "unknown option", new helpers say "--config is required".
	out, err := exec.CommandContext(probeCtx, path, "run", "--exit-on-stdin-eof").CombinedOutput()
	text := strings.ToLower(string(out))
	if strings.Contains(text, "unknown option") && strings.Contains(text, "exit-on-stdin-eof") {
		return false
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			// Could not execute the helper at all.
			return false
		}
	}
	return true
}

// helperRejectedStdinFlag recognises the retryable failure caused by an old
// helper that does not understand --exit-on-stdin-eof.
func helperRejectedStdinFlag(err error) bool {
	if err == nil {
		return false
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "unknown option") && strings.Contains(lower, "exit-on-stdin-eof")
}

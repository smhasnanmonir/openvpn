package profile

import (
	"fmt"
	"path/filepath"
	"strings"
)

// MaxCompanionBytes bounds a referenced certificate/key file.
const MaxCompanionBytes = 2 << 20

// InlineExternalFiles replaces `ca ca.crt`, `cert client.crt`, `key
// client.key`, `tls-auth ta.key` and similar references with their inline
// blocks, using the companion files the user selected. References that cannot
// be resolved fail the import instead of leaving a profile that would read an
// arbitrary path when the privileged helper runs it.
func InlineExternalFiles(config string, files map[string][]byte) (string, []string, error) {
	entries, trailing, err := scanConfig(config)
	if err != nil {
		return "", nil, err
	}
	existingKeyDirs := map[string]bool{}
	for _, entry := range entries {
		if entry.kind == entryLine && len(entry.args) > 0 && entry.args[0] == "key-direction" {
			value := ""
			if len(entry.args) > 1 {
				value = entry.args[1]
			}
			existingKeyDirs[value] = true
		}
	}
	out := make([]string, 0, len(entries))
	var warnings []string

	for _, entry := range entries {
		switch entry.kind {
		case entryInvalid:
			return "", nil, fmt.Errorf("invalid configuration line %d: %v", entry.line, entry.err)
		case entryBlock:
			if !entry.closed {
				return "", nil, fmt.Errorf("inline <%s> block is missing its </%s> end tag", entry.tag, entry.tag)
			}
			out = append(out, entry.raw...)
			continue
		}
		args := entry.args
		if len(args) == 0 {
			out = append(out, entry.raw...)
			continue
		}
		name := args[0]
		switch name {
		case "ca", "cert", "key", "tls-crypt", "tls-auth", "tls-crypt-v2":
			if len(args) < 2 {
				out = append(out, entry.raw...)
				continue
			}
			maxArgs := 2
			if name == "tls-auth" || name == "tls-crypt-v2" {
				maxArgs = 3
			}
			if len(args) > maxArgs {
				return "", nil, fmt.Errorf("%s has unexpected extra arguments", name)
			}
			base, err := referencedBase(args[1])
			if err != nil {
				return "", nil, fmt.Errorf("%s: %w", name, err)
			}
			data, found := files[base]
			if !found {
				return "", nil, fmt.Errorf("this profile references %q (%s), which was not selected. "+
					"Select the profile and its certificate/key files together, or use a profile "+
					"with inline <ca>/<cert>/<key> blocks", args[1], name)
			}
			if len(data) > MaxCompanionBytes {
				return "", nil, fmt.Errorf("referenced file %q is larger than %d bytes", base, MaxCompanionBytes)
			}
			body := strings.TrimSpace(string(data))
			if body == "" {
				return "", nil, fmt.Errorf("referenced file %q is empty", base)
			}
			out = append(out, "<"+name+">", body, "</"+name+">")
			warnings = append(warnings, fmt.Sprintf("inlined the referenced %s file %q", name, base))
			if name == "tls-auth" && len(args) == 3 {
				dir := args[2]
				if dir != "0" && dir != "1" {
					return "", nil, fmt.Errorf("tls-auth: invalid key direction %q (expected 0 or 1)", dir)
				}
				for existing := range existingKeyDirs {
					if existing != dir {
						return "", nil, fmt.Errorf("tls-auth key direction %s conflicts with the profile's key-direction %q", dir, existing)
					}
				}
				if !existingKeyDirs[dir] {
					out = append(out, "key-direction "+dir)
					existingKeyDirs[dir] = true
				}
			}
			if name == "tls-crypt-v2" && len(args) == 3 {
				switch args[2] {
				case "force-cookie", "allow-noncookie":
					// OpenVPN's inline <tls-crypt-v2> form ignores a trailing
					// argument; there is no separate directive for it, so the
					// flag cannot be carried by an inline-only profile. Keep
					// the flag text as a comment for the user/warning trail.
					warnings = append(warnings, fmt.Sprintf("the tls-crypt-v2 option %q cannot be combined with an inline key and was dropped", args[2]))
					out = append(out, "# tls-crypt-v2 option "+args[2]+" cannot be combined with an inline key")
				default:
					warnings = append(warnings, fmt.Sprintf("ignored unsupported tls-crypt-v2 argument %q", args[2]))
				}
			}
		case "auth-user-pass":
			if len(args) > 1 {
				// Keep the directive so Parse records NeedsPassword, but never
				// the file path: credentials come from the encrypted vault.
				out = append(out, "auth-user-pass")
				warnings = append(warnings, "removed the profile's auth-user-pass file reference; credentials are stored encrypted by the client")
			} else {
				out = append(out, entry.raw...)
			}
		case "askpass":
			if len(args) > 1 {
				out = append(out, "askpass")
				warnings = append(warnings, "removed the profile's askpass reference; the private-key password is stored encrypted by the client")
			} else {
				out = append(out, entry.raw...)
			}
		default:
			out = append(out, entry.raw...)
		}
	}
	return joinConfig(out, trailing), warnings, nil
}

func referencedBase(value string) (string, error) {
	v := strings.TrimSpace(value)
	if strings.HasPrefix(v, `"`) && strings.HasSuffix(v, `"`) && len(v) >= 2 {
		v = v[1 : len(v)-1]
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "", fmt.Errorf("empty file reference")
	}
	// Never follow a directory or an absolute path from a profile: match the
	// file the user selected by its base name only.
	if strings.ContainsAny(v, `/\`) {
		v = filepath.Base(v)
	}
	if v == "." || v == ".." || v == "" {
		return "", fmt.Errorf("unsupported file reference %q", value)
	}
	return v, nil
}

var forbiddenFileDirectives = map[string]bool{
	"http-proxy-user-pass":  true,
	"replay-persist":        true,
	"capath":                true,
	"pkcs12":                true,
	"extra-certs":           true,
	"crl-verify":            true,
	"dh":                    true,
	"secret":                true,
	"tmp-dir":               true,
	"dev-node":              true,
	"auth-gen-token-secret": true,
	"ifconfig-pool-persist": true,
	"win-sys":               true,
	"route-method":          true,
	"ip-win32":              true,
	"service":               true,
	"msg-channel":           true,
	"ignore-unknown-option": true,
}

// ValidateNoExternalFiles fails when a profile still points at a file outside
// itself after import, or contains a file-writing/file-reading option that is
// only safe in an inline PKI block.
func ValidateNoExternalFiles(config string) error {
	entries, _, err := scanConfig(config)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.kind {
		case entryInvalid:
			return fmt.Errorf("invalid configuration line %d: %v", entry.line, entry.err)
		case entryBlock:
			if !entry.closed {
				return fmt.Errorf("inline <%s> block is missing its </%s> end tag", entry.tag, entry.tag)
			}
			if forbiddenFileDirectives[entry.tag] || entry.tag == "http-proxy-user-pass" {
				return fmt.Errorf("the profile contains an inline <%s> block, which is not allowed", entry.tag)
			}
			continue
		}
		args := entry.args
		if len(args) == 0 {
			continue
		}
		name := args[0]
		switch {
		case name == "ca" || name == "cert" || name == "key" || name == "tls-auth" ||
			name == "tls-crypt" || name == "tls-crypt-v2" || name == "askpass" ||
			name == "auth-user-pass":
			if len(args) > 1 {
				return fmt.Errorf("the profile still references the external file %q (%s); import the profile with its companion files so its material is inline", args[1], name)
			}
		case name == "config":
			value := ""
			if len(args) > 1 {
				value = args[1]
			}
			return fmt.Errorf("the profile includes another file (config %s), which is not allowed", value)
		case name == "http-proxy":
			if len(args) > 3 {
				return fmt.Errorf("the profile's http-proxy option references an authentication file, which is not allowed")
			}
		case name == "socks-proxy":
			if len(args) > 3 {
				return fmt.Errorf("the profile's socks-proxy option references an authentication file, which is not allowed")
			}
		case forbiddenFileDirectives[name]:
			return fmt.Errorf("the profile contains the disallowed option %q, which may read or write a file", name)
		}
	}
	return nil
}

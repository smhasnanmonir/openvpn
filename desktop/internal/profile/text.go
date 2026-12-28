package profile

import (
	"errors"
	"fmt"
	"strings"
)

// splitConfig normalizes line endings and returns the body lines plus the
// original trailing newline so transforms can be idempotent.
func splitConfig(config string) ([]string, string) {
	trailing := trailingNewline(config)
	body := strings.TrimPrefix(config, "\xef\xbb\xbf")
	body = strings.TrimRight(body, "\r\n")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	body = strings.ReplaceAll(body, "\r", "\n")
	if body == "" {
		return nil, trailing
	}
	return strings.Split(body, "\n"), trailing
}

func joinConfig(lines []string, trailing string) string {
	// Drop empty lines that a transform may leave at the end, but keep interior
	// blank lines: profiles use them and they are harmless.
	end := len(lines)
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	body := strings.Join(lines[:end], "\n")
	if trailing == "" {
		return body
	}
	return body + trailing
}

func trailingNewline(config string) string {
	switch {
	case strings.HasSuffix(config, "\r\n"):
		return "\r\n"
	case strings.HasSuffix(config, "\n"):
		return "\n"
	case strings.HasSuffix(config, "\r"):
		return "\r"
	default:
		return ""
	}
}

const (
	// maxConfigLineBytes follows OpenVPN's OPTION_LINE_SIZE (256): the reader
	// uses fgets() chunks, so a raw line of 254+ bytes (including a trailing
	// \r, before stripping it) would be split into multiple option lines.
	maxConfigLineBytes = 254
	// maxConfigParms follows OpenVPN's MAX_PARMS (16): parse_line() stops
	// collecting after 15 tokens.
	maxConfigParms = 15
)

// isOptionSpace matches C isspace() in the C locale (and NUL, which terminates
// OpenVPN's parse_line input).
func isOptionSpace(b byte) bool {
	switch b {
	case 0, ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	default:
		return false
	}
}

// isInlineSpace matches C isspace() without NUL; NUL is not whitespace for
// inline-block line trimming.
func isInlineSpace(b byte) bool {
	switch b {
	case ' ', '\t', '\n', '\v', '\f', '\r':
		return true
	default:
		return false
	}
}

// TokenizeLine splits one OpenVPN configuration line exactly like OpenVPN's
// parse_line() followed by bypass_doubledash() (src/openvpn/options_parse.c).
//
// It handles double and single quotes, backslash escapes (\ \, \" and
// whitespace), comments that start a token with # or ;, splitting on any C
// isspace (including \v, \f and \r), and stripping a leading -- from the
// option name when the token is at least three bytes long.
//
// Lines that do not parse cleanly are rejected instead of being silently
// ignored: NUL bytes, unbalanced quotes, invalid backslash escapes and a
// trailing backslash return an error.
func TokenizeLine(line string) ([]string, error) {
	if strings.IndexByte(line, 0) >= 0 {
		return nil, errors.New("NUL byte in configuration line")
	}

	const (
		stateInitial = iota
		stateQuoted
		stateUnquoted
		stateSingleQuoted
		stateDone
	)

	var args []string
	var cur []byte
	state := stateInitial
	backslash := false

	for i := 0; i <= len(line); i++ {
		if i == len(line) && backslash {
			return nil, errors.New("trailing backslash")
		}
		var in byte
		if i < len(line) {
			in = line[i]
		}
		var out byte

		if !backslash && in == '\\' && state != stateSingleQuoted {
			backslash = true
		} else {
			switch state {
			case stateInitial:
				if !isOptionSpace(in) {
					if in == ';' || in == '#' { // comment
						return stripDoubledash(args), nil
					}
					if !backslash && in == '"' {
						state = stateQuoted
					} else if !backslash && in == '\'' {
						state = stateSingleQuoted
					} else {
						out = in
						state = stateUnquoted
					}
				}
			case stateUnquoted:
				if !backslash && isOptionSpace(in) {
					state = stateDone
				} else {
					out = in
				}
			case stateQuoted:
				if !backslash && in == '"' {
					state = stateDone
				} else {
					out = in
				}
			case stateSingleQuoted:
				if in == '\'' {
					state = stateDone
				} else {
					out = in
				}
			}
			if state == stateDone {
				args = append(args, string(cur))
				if len(args) > maxConfigParms {
					return nil, fmt.Errorf("too many arguments (maximum %d)", maxConfigParms)
				}
				cur = cur[:0]
				state = stateInitial
			}
			if backslash && out != 0 {
				if !(out == '\\' || out == '"' || isOptionSpace(out)) {
					return nil, fmt.Errorf("invalid backslash escape \\%c", out)
				}
			}
			backslash = false
		}

		if out != 0 {
			cur = append(cur, out)
		}
	}

	switch state {
	case stateInitial:
		// A trailing unquoted token is committed by the NUL terminator above.
	case stateQuoted:
		return nil, errors.New("unbalanced double quote")
	case stateSingleQuoted:
		return nil, errors.New("unbalanced single quote")
	default:
		return nil, errors.New("unterminated option token")
	}
	return stripDoubledash(args), nil
}

func stripDoubledash(args []string) []string {
	if len(args) > 0 && len(args[0]) >= 3 && strings.HasPrefix(args[0], "--") {
		args[0] = args[0][2:]
	}
	return args
}

type entryKind int

const (
	entryLine entryKind = iota
	entryBlock
	entryInvalid
)

// configEntry is one logical line or inline block from a configuration file.
type configEntry struct {
	kind   entryKind
	line   int
	raw    []string
	args   []string
	tag    string
	closed bool
	err    error
}

// validateRawConfig rejects profiles that OpenVPN would read differently from
// our line-based scanner: any NUL byte, or any raw line of 254+ bytes. The
// length is measured before stripping \r, and includes inline-block bodies.
func validateRawConfig(config string) error {
	if strings.IndexByte(config, 0) >= 0 {
		return errors.New("configuration contains a NUL byte")
	}
	start := 0
	line := 1
	for i := 0; i <= len(config); i++ {
		if i == len(config) || config[i] == '\n' {
			if i-start >= maxConfigLineBytes {
				return fmt.Errorf("configuration line %d is too long (maximum %d bytes)", line, maxConfigLineBytes-1)
			}
			if i == len(config) {
				break
			}
			start = i + 1
			line++
		}
	}
	return nil
}

// scanConfig tokenizes a configuration and groups inline blocks. OpenVPN's
// check_inline_file() treats a line whose only token is <tag> as the start of
// an inline block; the block ends at the first following line whose leading
// whitespace is followed by </tag> (case-sensitive, trailing text ignored).
func scanConfig(config string) ([]configEntry, string, error) {
	if err := validateRawConfig(config); err != nil {
		return nil, "", err
	}
	lines, trailing := splitConfig(config)
	entries := make([]configEntry, 0, len(lines))
	for i := 0; i < len(lines); {
		raw := lines[i]
		args, err := TokenizeLine(raw)
		if err != nil {
			entries = append(entries, configEntry{kind: entryInvalid, line: i + 1, raw: []string{raw}, err: err})
			i++
			continue
		}
		if tag, ok := inlineOpenToken(args); ok {
			j := i + 1
			for ; j < len(lines); j++ {
				if inlineCloseMatch(lines[j], tag) {
					break
				}
			}
			if j < len(lines) {
				entries = append(entries, configEntry{
					kind: entryBlock, line: i + 1, raw: lines[i : j+1],
					args: args, tag: tag, closed: true,
				})
				i = j + 1
			} else {
				entries = append(entries, configEntry{
					kind: entryBlock, line: i + 1, raw: lines[i:],
					args: args, tag: tag, closed: false,
				})
				i = len(lines)
			}
			continue
		}
		entries = append(entries, configEntry{kind: entryLine, line: i + 1, raw: []string{raw}, args: args})
		i++
	}
	return entries, trailing, nil
}

func inlineOpenToken(args []string) (string, bool) {
	if len(args) != 1 {
		return "", false
	}
	arg := args[0]
	if len(arg) >= 2 && arg[0] == '<' && arg[len(arg)-1] == '>' {
		return arg[1 : len(arg)-1], true
	}
	return "", false
}

// inlineCloseMatch reports whether line starts (after leading whitespace) with
// </tag>. OpenVPN compares bytes case-sensitively and ignores any text after
// the closing tag.
func inlineCloseMatch(line, tag string) bool {
	i := 0
	for i < len(line) && isInlineSpace(line[i]) {
		i++
	}
	return strings.HasPrefix(line[i:], "</"+tag+">")
}

// entryLines flattens entries back into raw lines.
func entryLines(entries []configEntry) []string {
	var out []string
	for _, e := range entries {
		out = append(out, e.raw...)
	}
	return out
}

// entryName returns the directive name exactly as written; OpenVPN option
// names are case-sensitive.
func entryName(e configEntry) string {
	if e.kind != entryLine || len(e.args) == 0 {
		return ""
	}
	return e.args[0]
}

func isCommentOrEmpty(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#") || strings.HasPrefix(t, ";")
}

// directive returns the option name exactly as written and the value tokens
// joined by spaces. It is a convenience wrapper around TokenizeLine for code
// that does not need the individual tokens or tokenization errors.
func directive(line string) (name, value string, ok bool) {
	args, err := TokenizeLine(line)
	if err != nil || len(args) == 0 {
		return "", "", false
	}
	return args[0], strings.Join(args[1:], " "), true
}

func directiveName(line string) (string, bool) {
	name, _, ok := directive(line)
	return name, ok
}

func hasDirective(config string, names ...string) bool {
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	entries, _, err := scanConfig(config)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if want[entryName(e)] {
			return true
		}
	}
	return false
}

// removeDirectives removes every real (non-comment) line whose directive name
// is in names. On a malformed profile it returns no configuration (fail closed).
func removeDirectives(config string, names ...string) string {
	entries, trailing, err := scanConfig(config)
	if err != nil {
		return ""
	}
	want := make(map[string]bool, len(names))
	for _, n := range names {
		want[n] = true
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.kind == entryLine && len(e.args) > 0 && want[e.args[0]] {
			continue
		}
		out = append(out, e.raw...)
	}
	return joinConfig(out, trailing)
}

// appendLines appends policy lines, dropping exact duplicates first so the
// transform is idempotent.
func appendLines(config string, additions ...string) string {
	lines, trailing := splitConfig(config)
	existing := make(map[string]bool, len(lines))
	for _, line := range lines {
		existing[strings.TrimSpace(line)] = true
	}
	for _, add := range additions {
		add = strings.TrimSpace(add)
		if add == "" || existing[add] {
			continue
		}
		lines = append(lines, add)
		existing[add] = true
	}
	return joinConfig(lines, trailing)
}

func fields(s string) []string { return strings.Fields(s) }

func containsFold(list []string, value string) bool {
	for _, v := range list {
		if strings.EqualFold(v, value) {
			return true
		}
	}
	return false
}

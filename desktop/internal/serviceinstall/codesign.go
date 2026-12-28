package serviceinstall

import "strings"

// codesignInfo is the parsed part of `codesign -dv --verbose=4` output.
type codesignInfo struct {
	TeamID      string
	Adhoc       bool
	DeveloperID bool
}

// parseCodesignDV parses `codesign -dv --verbose=4` output. Go ad-hoc signs
// darwin/arm64 binaries, which shows up as Signature=adhoc or
// flags=... (adhoc,...), and has no TeamIdentifier (TeamIdentifier=not set).
func parseCodesignDV(output string) codesignInfo {
	var info codesignInfo
	for _, raw := range strings.Split(output, "\n") {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "TeamIdentifier="):
			v := strings.TrimSpace(strings.TrimPrefix(line, "TeamIdentifier="))
			if !strings.EqualFold(v, "not set") {
				info.TeamID = v
			}
		case strings.HasPrefix(line, "Signature="):
			if strings.EqualFold(strings.TrimSpace(strings.TrimPrefix(line, "Signature=")), "adhoc") {
				info.Adhoc = true
			}
		case strings.HasPrefix(line, "flags="):
			if strings.Contains(line, "(adhoc") {
				info.Adhoc = true
			}
		case strings.HasPrefix(line, "Authority=Developer ID Application"):
			info.DeveloperID = true
		}
	}
	return info
}

// isRealDeveloperID reports whether the parsed signature is a real Developer
// ID Application signature (not ad-hoc and with a Team ID).
func (c codesignInfo) isRealDeveloperID() bool {
	return c.DeveloperID && !c.Adhoc && c.TeamID != ""
}

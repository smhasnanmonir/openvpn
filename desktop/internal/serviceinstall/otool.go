package serviceinstall

import "strings"

// parseOtoolDependencies parses `otool -L` output into dependency paths. The
// first line is the inspected file; each following line is "\t<path>
// (compatibility version ...)".
func parseOtoolDependencies(output string) []string {
	var deps []string
	for i, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || i == 0 {
			continue
		}
		if strings.HasSuffix(line, ":") && !strings.Contains(line, " (") {
			continue
		}
		idx := strings.Index(line, " (")
		if idx < 0 {
			idx = len(line)
		}
		dep := strings.TrimSpace(line[:idx])
		if dep != "" {
			deps = append(deps, dep)
		}
	}
	return deps
}

// trustedSystemDep reports whether dep is an Apple system library path. On
// macOS 11+ many of these live in the dyld shared cache and are not present
// as files on disk, so they must be trusted without stat'ing them.
func trustedSystemDep(dep string) bool {
	return strings.HasPrefix(dep, "/usr/lib/") || strings.HasPrefix(dep, "/System/Library/")
}

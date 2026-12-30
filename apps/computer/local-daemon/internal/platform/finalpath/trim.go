package finalpath

import "strings"

// TrimWindowsExtendedPrefix converts Windows extended drive and UNC paths
// (\\?\, \\.\, \\?\UNC\, \\.\UNC\, and their forward-slash variants) to
// ordinary paths. Other device and volume namespaces are returned unchanged.
func TrimWindowsExtendedPrefix(value string) string {
	if len(value) < 4 {
		return value
	}
	prefix := strings.ReplaceAll(value[:4], "/", `\`)
	if prefix != `\\?\` && prefix != `\\.\` {
		return value
	}
	rest := value[4:]
	if len(rest) >= 4 && strings.EqualFold(strings.ReplaceAll(rest[:4], "/", `\`), `UNC\`) {
		if strings.HasPrefix(value, "//") {
			return "//" + rest[4:]
		}
		return `\\` + rest[4:]
	}
	if len(rest) >= 3 && rest[1] == ':' && (rest[2] == '\\' || rest[2] == '/') {
		return rest
	}
	// Other device and volume namespaces have no ordinary DOS spelling.
	return value
}

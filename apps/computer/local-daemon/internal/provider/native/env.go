package native

import "strings"

func envEntries(entries []string, key, value string) []string {
	out := make([]string, 0, len(entries)+1)
	for _, entry := range entries {
		name, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, key) {
			continue
		}
		out = append(out, entry)
	}
	return append(out, key+"="+value)
}

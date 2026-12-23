package localtools

import "regexp"

var windowsTakeoverPipePattern = regexp.MustCompile(`^\\\\\.\\pipe\\linger-bt-[a-f0-9]{16,64}$`)

func validWindowsTakeoverPipeName(path string) bool {
	return windowsTakeoverPipePattern.MatchString(path)
}

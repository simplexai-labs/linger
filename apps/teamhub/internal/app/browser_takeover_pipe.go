package app

import "regexp"

var windowsTakeoverPipePattern = regexp.MustCompile(`^\\\\\.\\pipe\\linger-bt-[a-f0-9]{16,64}$`)

func validWindowsTakeoverPipeName(socket string) bool {
	return windowsTakeoverPipePattern.MatchString(socket)
}

//go:build windows

package harnessdescriptor

import "os"

func openRegularDescriptorFile(path string) (*os.File, bool, error) {
	file, err := os.Open(path)
	return file, false, err
}

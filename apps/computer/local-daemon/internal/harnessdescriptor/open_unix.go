//go:build !windows

package harnessdescriptor

import (
	"errors"
	"os"
	"syscall"
)

// openRegularDescriptorFile opens path without following symlinks and without
// blocking on FIFOs or special device files.
func openRegularDescriptorFile(path string) (*os.File, bool, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		unsafe := errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) || errors.Is(err, syscall.EOPNOTSUPP)
		return nil, unsafe, err
	}
	return file, false, nil
}

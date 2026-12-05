package native

import (
	"fmt"
	"io"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

// readNativeMetadataFile reads an operator-owned configuration or login file
// without following links, accepting hard links, or copying unsafe file types.
// Inherited read permissions are allowed; the private destination copy remains
// owner-only.
func readNativeMetadataFile(path, label string, maxBytes int64) ([]byte, error) {
	file, err := privatefs.OpenRead(path, false)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", label)
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("%s exceeds size limit", label)
	}
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("%s exceeds size limit", label)
	}
	return data, nil
}

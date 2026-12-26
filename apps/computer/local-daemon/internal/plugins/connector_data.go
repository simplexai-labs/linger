package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/simplexai-labs/linger/apps/computer/local-daemon/internal/platform/privatefs"
)

// ConnectorDataFile gives a stdio server a private file outside the immutable bundle.
type ConnectorDataFile struct {
	Env  string `json:"env" yaml:"env"`
	Name string `json:"name" yaml:"name"`
}

var dataFileName = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9._-]{0,62}[a-zA-Z0-9_-])?$`)

var reservedDataName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])(\.|$)`)

func (f ConnectorDataFile) valid() bool {
	return !IsForbiddenEnvKey(f.Env) && dataFileName.MatchString(f.Name) && !reservedDataName.MatchString(f.Name) && filepath.IsLocal(f.Name)
}

func (m *Manager) connectorDataPath(pluginID string, c ConnectorSpec) (string, error) {
	dir := filepath.Join(filepath.Dir(m.pluginsDir), "plugin-data")
	for _, part := range []string{"", pluginID, c.ID} {
		dir = filepath.Join(dir, part)
		if err := privatefs.EnsureDir(dir); err != nil {
			return "", err
		}
	}
	dest := filepath.Join(dir, c.DataFile.Name)
	if info, err := os.Lstat(dest); err == nil {
		if !info.Mode().IsRegular() {
			return "", errors.New("invalid connector data file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return dest, nil
}

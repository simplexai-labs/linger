package native

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Desktop can still use the Kit harness for Pi. The daemon owns subscription
// pins, which are validated separately by runtimesetup.TestSubscriptionLock.
func TestDesktopKitInstallsRuntimesTheDaemonAccepts(t *testing.T) {
	files, err := filepath.Glob("../../../../../desktop/distribution/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("desktop distributions: %v %v", files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var distribution struct {
			LocalmodelsTool struct {
				Version          string            `json:"version"`
				URL              string            `json:"url"`
				RuntimeVersions  map[string]string `json:"runtimeVersions"`
				RuntimeBaselines map[string]string `json:"runtimeBaselines"`
			} `json:"localmodelsTool"`
		}
		if err := json.Unmarshal(data, &distribution); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		if distribution.LocalmodelsTool.Version == "" {
			t.Errorf("%s: localmodelsTool.version is empty", filepath.Base(file))
		} else if !strings.Contains(distribution.LocalmodelsTool.URL, "/"+distribution.LocalmodelsTool.Version+"/") {
			t.Errorf("%s: localmodelsTool.version %q does not match url %q", filepath.Base(file), distribution.LocalmodelsTool.Version, distribution.LocalmodelsTool.URL)
		}
		tool := distribution.LocalmodelsTool
		if err := RequireVersion("pi", tool.RuntimeVersions["pi"]); err != nil {
			t.Errorf("%s: Kit Pi version: %v", filepath.Base(file), err)
		}
		if err := RequireVersion("pi", tool.RuntimeBaselines["pi"]); err != nil {
			t.Errorf("%s: Kit Pi baseline: %v", filepath.Base(file), err)
		}
	}
}

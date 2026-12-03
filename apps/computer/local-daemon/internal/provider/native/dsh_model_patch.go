package native

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// prepareDSHModelPatch writes the per-Run ACP route before the session is
// created. DSH 0.2.2 can advertise a model in session/new and then lose that
// provider catalog on the follow-up set_config_option request; selecting the
// route in the ACP plugin config avoids that second catalog query entirely.
func prepareDSHModelPatch(selector, tempBase string) (string, func(), error) {
	selector = strings.TrimSpace(selector)
	if selector == "" || selector == dshDefaultModel {
		return "", func() {}, nil
	}
	provider, model, ok := decodeDSHModelValue(selector)
	if !ok {
		return "", nil, fmt.Errorf("DSH model must be a provider/model selector")
	}
	providerJSON, _ := json.Marshal(provider)
	modelJSON, _ := json.Marshal(model)
	patch := fmt.Sprintf("- id: acp\n  config:\n    provider: %s\n    model: %s\n", providerJSON, modelJSON)
	file, err := os.CreateTemp(tempBase, "linger-dsh-model-*.yml")
	if err != nil {
		return "", nil, fmt.Errorf("prepare DSH model patch: %w", err)
	}
	path := file.Name()
	release := func() { _ = os.Remove(path) }
	if _, err := file.WriteString(patch); err != nil {
		_ = file.Close()
		release()
		return "", nil, fmt.Errorf("write DSH model patch: %w", err)
	}
	if err := file.Close(); err != nil {
		release()
		return "", nil, fmt.Errorf("close DSH model patch: %w", err)
	}
	return path, release, nil
}

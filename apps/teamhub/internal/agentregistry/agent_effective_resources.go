package agentregistry

import (
	"crypto/sha256"
	"encoding/hex"
)

// EffectiveResourcesDigest folds only the deployment-level connected app
// capability into the Skill digest. Per-user connected app accounts and web
// search keys are delivered incrementally via turn context rather than baked
// into the Runtime developer instructions, so changing them does not invalidate
// the digest or replace a live Runtime. With connected apps enabled it stays
// the Skill digest.
func EffectiveResourcesDigest(skillDigest string, connectedApps bool, appKeys []string, webSearchBackends ...string) string {
	_ = appKeys
	_ = webSearchBackends
	if connectedApps {
		return skillDigest
	}
	sum := sha256.Sum256([]byte(skillDigest + "\nconnected_apps=false"))
	return hex.EncodeToString(sum[:])
}

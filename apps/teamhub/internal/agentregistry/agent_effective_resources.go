package agentregistry

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// EffectiveResourcesDigest folds the connected app capability, the apps the
// Agent may query, and any saved web search key backends into the Skill digest,
// preserving the legacy digest for older Agent Services that still bake them
// into developer instructions. With connected apps, no app account, and no web
// search key it stays the Skill digest.
func EffectiveResourcesDigest(skillDigest string, connectedApps bool, appKeys []string, webSearchBackends ...string) string {
	if connectedApps && len(appKeys) == 0 && len(webSearchBackends) == 0 {
		return skillDigest
	}
	var b strings.Builder
	b.WriteString(skillDigest)
	if !connectedApps {
		b.WriteString("\nconnected_apps=false")
	} else if len(appKeys) > 0 {
		b.WriteString("\nconnected_app_keys=")
		b.WriteString(strings.Join(appKeys, ","))
	}
	if len(webSearchBackends) > 0 {
		b.WriteString("\nweb_search_key_backends=")
		b.WriteString(strings.Join(webSearchBackends, ","))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// RuntimeResourcesDigest folds only the deployment-level connected app
// capability into the Skill digest. Newer Agent Services compare it at Run
// boundaries so per-user connected app accounts and web search keys delivered
// via turn context do not replace a live Runtime. With connected apps enabled
// it stays the Skill digest.
func RuntimeResourcesDigest(skillDigest string, connectedApps bool) string {
	if connectedApps {
		return skillDigest
	}
	sum := sha256.Sum256([]byte(skillDigest + "\nconnected_apps=false"))
	return hex.EncodeToString(sum[:])
}

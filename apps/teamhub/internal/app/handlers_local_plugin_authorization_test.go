package app

import (
	"strings"
	"testing"

	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestLocalPluginAuthorizationRequest(t *testing.T) {
	id, fp := "chat", strings.Repeat("a", 64)
	req := httpapi.PluginConfigureRequest{AuthorizeConnector: &id}
	if validPluginConfigureRequest(req) {
		t.Fatal("missing fingerprint")
	}
	req.Fingerprint = &fp
	if !validPluginConfigureRequest(req) {
		t.Fatal("rejected authorization")
	}
	req.SignIn = new(bool)
	if validPluginConfigureRequest(req) {
		t.Fatal("combined a connector and a runtime sign-in")
	}
	req.SignIn = nil
	req.DisconnectConnector = &id
	if validPluginConfigureRequest(req) {
		t.Fatal("accepted simultaneous login and disconnect")
	}
	req.AuthorizeConnector = nil
	if !validPluginConfigureRequest(req) {
		t.Fatal("rejected disconnect")
	}
	req.Enabled = new(bool)
	if validPluginConfigureRequest(req) {
		t.Fatal("combined auth and mutation")
	}
}

func TestClearPluginKeysMustBeDistinct(t *testing.T) {
	keys := []string{"TOKEN", "OTHER"}
	req := httpapi.PluginConfigureRequest{ClearEnvKeys: &keys}
	if !validPluginConfigureRequest(req) {
		t.Fatal("distinct clear keys rejected")
	}
	keys[1] = keys[0]
	if validPluginConfigureRequest(req) {
		t.Fatal("duplicate clear keys accepted")
	}
}

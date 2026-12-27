package imchannel

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/simplexai-labs/linger/apps/teamhub/internal/store"
)

type unavailableCatalogNode struct{ *fakeNode }

func (*unavailableCatalogNode) Plugins(context.Context) ([]Plugin, error) {
	return nil, errors.New("catalog unavailable")
}

func TestInboundScopeSurvivesResumeAndChangesOnNewPairing(t *testing.T) {
	fs := newFakeStore()
	fc := &fakeCollab{}
	svc := New(fs, fc, &fakeDecisions{}, testSecretBox(t), &unavailableCatalogNode{&fakeNode{}}, nil)
	for i, session := range []string{"seal1", "seal1", "seal2"} {
		bindingID := fmt.Sprintf("binding%d", i)
		fs.bindings[bindingID] = store.ImChannelBinding{ID: bindingID, SealedCredentials: []byte(session), TenantID: "ten_1", AccountID: "acc_1", HumanActorID: "act_1", Provider: "plugin.demo.chat", Enabled: true, ConfigJson: []byte(`{"remote_user_id":"a"}`)}
		_, err := svc.IngestInbound(t.Context(), bindingID, InboundInput{ExternalID: "123", SenderExternalID: "a", Text: "hello", AdapterStatePatch: map[string]any{"cursor": "123"}})
		if err != nil {
			t.Fatal(err)
		}
		delete(fs.bindings, bindingID)
	}
	if len(fc.keys) != 3 || fc.keys[0] != fc.keys[1] || fc.keys[0] == fc.keys[2] {
		t.Fatalf("unexpected pairing scopes: %v", fc.keys)
	}
}

func TestResumeWithoutLivePluginCatalog(t *testing.T) {
	fs := newFakeStore()
	svc := New(fs, &fakeCollab{}, &fakeDecisions{}, testSecretBox(t), &unavailableCatalogNode{&fakeNode{}}, nil)
	fs.bindings["binding3"] = store.ImChannelBinding{ID: "binding3", TenantID: "ten_1", AccountID: "acc_1", HumanActorID: "act_1", Provider: "wechat", Enabled: false}
	_, err := svc.SetEnabled(t.Context(), "ten_1", "acc_1", "act_1", "wechat", true)
	if err != nil {
		t.Fatal(err)
	}
}

func TestResumeRequiresRetainedComputerBeforeOpeningRoom(t *testing.T) {
	fs, fc := newFakeStore(), &fakeCollab{}
	svc := New(fs, fc, &fakeDecisions{}, testSecretBox(t), &fakeNode{}, nil)
	const provider = "plugin.demo.chat"
	fs.bindings["binding"] = store.ImChannelBinding{ID: "binding", TenantID: "ten", HumanActorID: "actor", Provider: provider, ConfigJson: []byte(`{"computer_id":"comp"}`)}
	fs.computer = store.RuntimeLocalComputer{ComputerID: "comp", OwnerTenantID: "ten", OwnerActorID: "actor"}
	fs.computer.RemovedAt.Valid = true
	if _, err := svc.SetEnabled(t.Context(), "ten", "account", "actor", provider, true); !errors.Is(err, ErrConflict) || fc.openCalls != 0 {
		t.Fatalf("removed computer: %v, room opens: %d", err, fc.openCalls)
	}
	fs.computer.RemovedAt.Valid = false
	if b, err := svc.SetEnabled(t.Context(), "ten", "account", "actor", provider, true); err != nil || !b.Enabled || fc.openCalls != 1 {
		t.Fatalf("retained computer: %v, room opens: %d", err, fc.openCalls)
	}
}

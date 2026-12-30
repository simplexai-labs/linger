package collaboration

import (
	"errors"
	"strings"
	"testing"

	httpapi "github.com/simplexai-labs/linger/contracts-go/teamhubpublic"
)

func TestNormalizeChatLayout(t *testing.T) {
	id, missing := "first", "missing"
	valid := func() httpapi.ChatLayout {
		return httpapi.ChatLayout{
			Groups:     []httpapi.ChatGroup{{GroupId: id, Name: "  Café  "}},
			Placements: []httpapi.ChatPlacement{{RoomId: "a", GroupId: &id}, {RoomId: "b"}},
		}
	}
	layout := valid()
	ids, err := normalizeChatLayout(layout)
	if err != nil || len(ids) != 1 || ids[0] != id || layout.Groups[0].Name != "Café" {
		t.Fatalf("normalized layout = %+v, %v", layout, err)
	}
	for name, change := range map[string]func(*httpapi.ChatLayout){
		"negative revision":  func(l *httpapi.ChatLayout) { l.Revision = -1 },
		"missing groups":     func(l *httpapi.ChatLayout) { l.Groups = nil },
		"missing placements": func(l *httpapi.ChatLayout) { l.Placements = nil },
		"empty group ID":     func(l *httpapi.ChatLayout) { l.Groups[0].GroupId = "" },
		"duplicate group":    func(l *httpapi.ChatLayout) { l.Groups = append(l.Groups, l.Groups[0]) },
		"blank name":         func(l *httpapi.ChatLayout) { l.Groups[0].Name = " \t " },
		"long name":          func(l *httpapi.ChatLayout) { l.Groups[0].Name = strings.Repeat("é", 101) },
		"missing group":      func(l *httpapi.ChatLayout) { l.Placements[1].GroupId = &missing },
		"duplicate room":     func(l *httpapi.ChatLayout) { l.Placements[1].RoomId = "a" },
		"empty room":         func(l *httpapi.ChatLayout) { l.Placements[1].RoomId = "" },
	} {
		l := valid()
		change(&l)
		if _, err := normalizeChatLayout(l); !errors.Is(err, ErrInvalidChatLayout) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

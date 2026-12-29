package voicequicknotes

import (
	"encoding/json"
	"flag"
	"strings"
	"testing"
)

func TestParseKeepsNotesWithinTheMessageBounds(t *testing.T) {
	notes, err := Parse([]byte(`{"title":"  Product direction   and pricing  ","sections":[
		{"heading":"Pricing","bullets":["Wrap the experience as an API","", "Open the SDK, charge for service","Charge per seat","One too many"]},
		{"heading":"","bullets":["A section without a heading is dropped"]},
		{"heading":"Empty section","bullets":["  "]},
		{"heading":"Audience","bullets":["Founders and investors"]},
		{"heading":"Moat","bullets":["Context"]},
		{"heading":"Next steps","bullets":["Dogfood"]},
		{"heading":"Fifth section","bullets":["Past the limit"]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if notes.Title != "Product direction and pricing" || len(notes.Sections) != maxSections {
		t.Fatalf("notes=%+v", notes)
	}
	if first := notes.Sections[0]; first.Heading != "Pricing" || len(first.Bullets) != maxBullets || first.Bullets[1] != "Open the SDK, charge for service" {
		t.Fatalf("first section=%+v", first)
	}
	if notes.Sections[1].Heading != "Audience" || notes.Sections[3].Heading != "Next steps" {
		t.Fatalf("sections=%+v", notes.Sections)
	}
}

func TestParseClipsLongTextByRuneAndRejectsEmptyNotes(t *testing.T) {
	// A three-byte character, so clipping by bytes would split it.
	longTitle := strings.Repeat("\u957f", maxTitleRunes+10)
	long := strings.Repeat("\u957f", maxBulletRunes+10)
	notes, err := Parse([]byte(`{"title":"` + longTitle + `","sections":[{"heading":"H","bullets":["` + long + `"]}]}`))
	if err != nil || len([]rune(notes.Title)) != maxTitleRunes || !strings.HasSuffix(notes.Title, "…") || len([]rune(notes.Sections[0].Bullets[0])) != maxBulletRunes || !strings.HasSuffix(notes.Sections[0].Bullets[0], "…") {
		t.Fatalf("notes=%+v err=%v", notes, err)
	}
	for _, raw := range []string{`{"title":"","sections":[{"heading":"H","bullets":["b"]}]}`, `{"title":"T","sections":[]}`, `not json`} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Fatalf("%s parsed", raw)
		}
	}
}

func TestQuickNotesLanguage(t *testing.T) {
	const fallback = "meeting's own language"
	if !strings.Contains(quickNotesInstructions(""), fallback) {
		t.Fatal("unset preference should follow the transcript")
	}
	for _, language := range []string{"en", "zh-CN"} {
		got := quickNotesInstructions(language)
		if !strings.Contains(got, "title, section headings and all bullets in "+language+",") || strings.Contains(got, fallback) {
			t.Fatalf("ambiguous instructions for %s: %s", language, got)
		}
	}
}

func TestSimplifiesOnlyNewChineseQuickNotes(t *testing.T) {
	const original, simplified = "\u6703\u8b70", "\u4f1a\u8bae"
	literal := "\u201c" + original + "\u201d `" + original + "` [doc](https://example.org/" + original + ")"
	raw := []byte(`{"title":"` + original + `","sections":[{"heading":"` + original + `","bullets":["` + original + ` ` + literal + `"]}]}`)
	for _, language := range []string{"zh-CN", "en", ""} {
		notes, err := parseGenerated(raw, language)
		if err != nil {
			t.Fatal(err)
		}
		expected := original
		if language == "zh-CN" {
			expected = simplified
		}
		section := notes.Sections[0]
		if notes.Title != expected || section.Heading != expected || section.Bullets[0] != expected+" "+literal {
			t.Fatalf("language %q: %+v", language, notes)
		}
	}
}

func TestQuickNotesPreserveVerbatimSpans(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"\u4ed6\u8aaa\u2018\u539f\u8a71\u2019\u5f8c\u958b\u6703", "\u4ed6\u8bf4\u2018\u539f\u8a71\u2019\u540e\u5f00\u4f1a"},
		{"\u4ed6\u8aaa'\u539f\u8a71'\u5f8c\u958b\u6703", "\u4ed6\u8bf4'\u539f\u8a71'\u540e\u5f00\u4f1a"},
		{"\u6703\u8b70\u201c\u539f\u8a71\u2018\u539f\u8a71\u2019\u5167\u5bb9\u201d\u7d50\u675f", "\u4f1a\u8bae\u201c\u539f\u8a71\u2018\u539f\u8a71\u2019\u5167\u5bb9\u201d\u7ed3\u675f"},
		{"\u898bhttps://example.org/\u8cc7\u6599\u3002\u6703\u8b70\u7d50\u675f", "\u89c1https://example.org/\u8cc7\u6599\u3002\u4f1a\u8bae\u7ed3\u675f"},
		{"\u6703\u8b70\u300c\u672a\u914d\u5c0d `\u6703\u8b70`", "\u4f1a\u8bae\u300c\u672a\u914d\u5bf9 `\u6703\u8b70`"},
		{"Alice's \u6703\u8b70 Bob's", "Alice's \u4f1a\u8bae Bob's"},
		{"Alice\u2019s \u6703\u8b70 \u201c\u539f\u8a71\u201d", "Alice\u2019s \u4f1a\u8bae \u201c\u539f\u8a71\u201d"},
		{"Alice's \u6703\u8b70 \u201c\u539f\u8a71\u201d", "Alice's \u4f1a\u8bae \u201c\u539f\u8a71\u201d"},
		{"\u6703\u8b70\u300c\u8a18\u9304\u300e\u539f\u8a71\u300f\u5167\u5bb9\u300d\u7d50\u675f", "\u4f1a\u8bae\u300c\u8a18\u9304\u300e\u539f\u8a71\u300f\u5167\u5bb9\u300d\u7ed3\u675f"},
		{"\u6703\u8b70 \u2018Alice\u2019s \u539f\u8a71\u2019 \u7d50\u675f", "\u4f1a\u8bae \u2018Alice\u2019s \u539f\u8a71\u2019 \u7ed3\u675f"},
		{"\u6703\u8b70 'Bob's \u539f\u8a71' \u7d50\u675f", "\u4f1a\u8bae 'Bob's \u539f\u8a71' \u7ed3\u675f"},
		{"\u6703\u8b70 \"\u539f\u8a71\" \u7d50\u675f", "\u4f1a\u8bae \"\u539f\u8a71\" \u7ed3\u675f"},
		{"\u898bhttps://example.org/\u8cc7\u6599\uff0c\u6703\u8b70\u7d50\u675f\u3002", "\u89c1https://example.org/\u8cc7\u6599\uff0c\u4f1a\u8bae\u7ed3\u675f\u3002"},
		{"[https://example.org/\u8cc7\u6599]\u6703\u8b70", "[https://example.org/\u8cc7\u6599]\u4f1a\u8bae"},
		{"\u6703\u8b70 \u201c\u539f\u8a71 `x` https://example.org/\u8cc7\u6599\u201d\u7d50\u675f", "\u4f1a\u8bae \u201c\u539f\u8a71 `x` https://example.org/\u8cc7\u6599\u201d\u7ed3\u675f"},
		{"\u6703\u8b70 [[source:\u6703\u8b70]] [\u93c8\u63a5](https://test/\u8cc7\u6599) `\u6703\u8b70`", "\u4f1a\u8bae [[source:\u6703\u8b70]] [\u93c8\u63a5](https://test/\u8cc7\u6599) `\u6703\u8b70`"},
		{"\u4f47\u5217 \u7db2\u8def \u8cc7\u6599\u5eab", "\u4f2b\u5217 \u7f51\u8def \u8d44\u6599\u5e93"},
	} {
		raw, err := json.Marshal(Notes{Title: "Summary", Sections: []Section{{Heading: "Notes", Bullets: []string{tt.input}}}})
		if err != nil {
			t.Fatal(err)
		}
		notes, err := parseGenerated(raw, "zh-CN")
		if err != nil {
			t.Fatal(err)
		}
		if got := notes.Sections[0].Bullets[0]; got != tt.want {
			t.Errorf("input %q: got %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestQuickNotesDoNotRegisterDictionaryFlags(t *testing.T) {
	if flag.Lookup("dir") != nil {
		t.Fatal("Quick Notes must not register a global dictionary flag")
	}
}

package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOptionalNullableStringAndPushKeyParsing(t *testing.T) {
	type payload struct {
		Key optionalNullableString `json:"push_public_key"`
	}

	var omitted payload
	if err := json.Unmarshal([]byte(`{}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if update, key, ok := parseOptionalPushPublicKey(omitted.Key); !ok || update || key != nil {
		t.Fatalf("omitted: update=%v key=%v ok=%v", update, key, ok)
	}

	var explicitNull payload
	if err := json.Unmarshal([]byte(`{"push_public_key":null}`), &explicitNull); err != nil {
		t.Fatal(err)
	}
	if update, key, ok := parseOptionalPushPublicKey(explicitNull.Key); !ok || !update || key != nil {
		t.Fatalf("null: update=%v key=%v ok=%v", update, key, ok)
	}

	var emptyStr payload
	if err := json.Unmarshal([]byte(`{"push_public_key":""}`), &emptyStr); err != nil {
		t.Fatal(err)
	}
	if update, key, ok := parseOptionalPushPublicKey(emptyStr.Key); !ok || !update || key != nil {
		t.Fatalf("empty: update=%v key=%v ok=%v", update, key, ok)
	}

	var validKey payload
	if err := json.Unmarshal([]byte(`{"push_public_key":"eaYx7t4b-cmPEgMs3q3Q56B5OY_HhriMyEbsia-FpRo"}`), &validKey); err != nil {
		t.Fatal(err)
	}
	if update, key, ok := parseOptionalPushPublicKey(validKey.Key); !ok || !update || len(key) != 32 {
		t.Fatalf("valid: update=%v len=%d ok=%v", update, len(key), ok)
	}

	var invalidKey payload
	if err := json.Unmarshal([]byte(`{"push_public_key":"not-a-valid-key"}`), &invalidKey); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := parseOptionalPushPublicKey(invalidKey.Key); ok {
		t.Fatal("accepted invalid push_public_key")
	}

	var wrongType payload
	if err := json.Unmarshal([]byte(`{"push_public_key":123}`), &wrongType); err == nil {
		t.Fatal("accepted non-string push_public_key")
	}
}

func TestParseOptionalPushLanguage(t *testing.T) {
	if lang, ok := parseOptionalPushLanguage(nil); !ok || lang != "" {
		t.Fatalf("nil: lang=%q ok=%v", lang, ok)
	}
	for _, valid := range []string{"en", "zh-CN", "zh_Hans"} {
		v := valid
		if lang, ok := parseOptionalPushLanguage(&v); !ok || lang != valid {
			t.Fatalf("%q: lang=%q ok=%v", valid, lang, ok)
		}
	}
	for _, bad := range []string{"", "   ", "zh CN", strings.Repeat("a", 17), "en/US"} {
		v := bad
		if _, ok := parseOptionalPushLanguage(&v); ok {
			t.Fatalf("accepted invalid language %q", bad)
		}
	}
}

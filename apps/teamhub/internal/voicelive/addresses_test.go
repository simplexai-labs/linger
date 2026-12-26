package voicelive

import "testing"

// Misheard recipients resemble a known address in the part before @, in the
// domain, or in both; addresses like none of the known ones stay as heard.
func TestSuggestRecipientsComparesNameAndDomainApart(t *testing.T) {
	known := []string{"Catherine@northstar.com", "alexlin01@163.com", "samknight@gmail.com", "alexlin01@gmail.com"}
	for _, check := range []struct{ heard, suggested string }{
		{"catherina@nortstar.com", "Catherine@northstar.com"},
		{"catherin@northstar.com", "Catherine@northstar.com"},
		{"catheline@northstar.com", "Catherine@northstar.com"},
		{"catherin@northstarr.com", "Catherine@northstar.com"},
		{"catherine@gmail.com", "Catherine@northstar.com"},
		{"xxx@northsta.com", "xxx@northstar.com"},
		{"lisa@northst.com", "lisa@northstar.com"},
		{"lisa@northstar.co", "lisa@northstar.com"},
		{"bob@gmial.com", "bob@gmail.com"},
		{"bob@136.com", "bob@163.com"},
		{"catherine@northstar.com", ""},
		{"xxx@northstar.com", ""},
		{"lisa@westbrook.com", ""},
		{"jordan@gmail.com", ""},
		{"john.doe@acme.com", ""},
		{"amy@sina.com", ""},
		{"amy@apple.com", ""},
		{"amy@westbrook.ai", ""},
		{"amy@qq.com", ""},
		{"amy@northstar.org", ""},
		{"amy@northstar.cn", ""},
	} {
		got := SuggestRecipients(check.heard, "", known)
		suggested := ""
		if len(got) == 1 {
			suggested = got[0].Suggested
		}
		if len(got) > 1 || suggested != check.suggested {
			t.Errorf("%s: got %+v, want %q", check.heard, got, check.suggested)
		}
	}
}

func TestSuggestRecipientsCoversToAndCcOnce(t *testing.T) {
	known := []string{"amy.chen@northwind.io"}
	got := SuggestRecipients("amy.chan@northwind.io, kevin@acme.com", "AMY.CHAN@northwind.io; lee@northwin.io", known)
	if len(got) != 2 || got[0] != (RecipientSuggestion{"amy.chan@northwind.io", "amy.chen@northwind.io"}) ||
		got[1] != (RecipientSuggestion{"lee@northwin.io", "lee@northwind.io"}) {
		t.Fatalf("got %+v", got)
	}
	if got := SuggestRecipients("not an address", "", known); got != nil {
		t.Fatalf("malformed got %+v", got)
	}
	if got := SuggestRecipients("amy@x.io", "", nil); got != nil {
		t.Fatalf("no known got %+v", got)
	}
}

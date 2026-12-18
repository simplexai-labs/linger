package composio

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPreferredMailBodyBoundsTheCombinedParts(t *testing.T) {
	for _, test := range []struct {
		name      string
		parts     []gmailPart
		limit     int
		want      string
		truncated bool
	}{
		{"plain overflow", []gmailPart{authoredTestPart("text/plain", "abc"), authoredTestPart("text/plain", "def"), authoredTestPart("text/plain", "ghi")}, 8, "abc\n\ndef", true},
		{"exact limit", []gmailPart{authoredTestPart("text/plain", "abc"), authoredTestPart("text/plain", "def")}, 8, "abc\n\ndef", false},
		{"Unicode boundary", []gmailPart{authoredTestPart("text/plain", "é"), authoredTestPart("text/plain", "\U0001f642")}, 7, "é\n\n", true},
		{"HTML overflow", []gmailPart{authoredTestPart("text/html", "<p>abc</p>"), authoredTestPart("text/html", "<p>def</p>")}, 6, "abc\n\nd", true},
		{"unused HTML does not truncate plain", []gmailPart{authoredTestPart("text/plain", "abc"), authoredTestPart("text/html", "<p>longer HTML alternative</p>")}, 8, "abc", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			body, truncated, err := preferredBody(gmailPart{MimeType: "multipart/mixed", Parts: test.parts}, test.limit)
			if err != nil || body != test.want || truncated != test.truncated || len(body) > test.limit || !utf8.ValidString(body) {
				t.Fatalf("body=%q truncated=%v error=%v; want %q truncated=%v", body, truncated, err, test.want, test.truncated)
			}
		})
	}
}

func TestMailImportMarksCombinedBodyTruncation(t *testing.T) {
	client := &Client{maxBodyBytes: 8, maxThreadBytes: 256 << 10}
	message := importMessage("sections", []string{"SENT"}, map[string]string{"Subject": "Sections", "From": "Owner <owner@example.test>"}, "")
	message.Payload = gmailPart{MimeType: "multipart/mixed", Parts: []gmailPart{
		authoredTestPart("text/plain", "abc"),
		authoredTestPart("text/plain", "def"),
		authoredTestPart("text/plain", "ghi"),
	}}
	document, err := client.renderImportedMail("gmail", message)
	if err != nil {
		t.Fatal(err)
	}
	markdown := string(document.Markdown)
	if !strings.Contains(markdown, "- Body: truncated at the configured import limit\n") || !strings.HasSuffix(markdown, "\nabc\n\ndef\n") {
		t.Fatalf("mail import did not retain a bounded, marked body: %q", markdown)
	}
}

package feishu

import (
	"errors"
	"fmt"
	"testing"
)

func TestDraftRebuildPreservesDeclaredTextCharset(t *testing.T) {
	for _, mediaType := range []string{"text/plain", "text/html"} {
		t.Run(mediaType, func(t *testing.T) {
			raw := []byte(fmt.Sprintf("Subject: =?windows-1252?Q?caf=E9?=\r\nContent-Type: %s; charset=windows-1252\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\ncaf=E9 =80", mediaType))
			msg, err := ParseMessage(raw)
			if err != nil {
				t.Fatal(err)
			}
			body := msg.Text
			if mediaType == "text/html" {
				body = msg.HTML
			}
			if body != "café €" || msg.Subject != "café" {
				t.Fatalf("body = %q, subject = %q", body, msg.Subject)
			}
			rebuilt, err := BuildMessage(msg)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := ParseMessage(rebuilt)
			if err != nil || parsed.Text != msg.Text || parsed.HTML != msg.HTML || parsed.Subject != msg.Subject {
				t.Fatalf("rebuilt = %+v, err = %v", parsed, err)
			}
		})
	}
	_, err := ParseMessage([]byte("Content-Type: text/plain; charset=unknown-charset\r\n\r\nOriginal body"))
	if !errors.Is(err, ErrMalformedMessage) {
		t.Fatalf("unknown charset error = %v", err)
	}
}

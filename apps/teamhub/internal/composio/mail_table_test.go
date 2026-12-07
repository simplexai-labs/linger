package composio

import (
	"encoding/base64"
	"testing"
)

func TestMailHTMLTableKeepsCellsAndRowsSeparate(t *testing.T) {
	const body = `<p>Invoice</p><table><tr><th>Item</th><th>Quantity</th><th>Price</th></tr>` +
		`<tr><td><b>Widget</b></td><td>2</td><td>$10</td></tr><tr><td>Total</td><td></td><td>$20</td></tr></table>` +
		`<p>billing@<span>example.test</span></p>`
	const want = "Invoice\nItem Quantity Price\nWidget 2 $10\nTotal $20\nbilling@example.test"
	if got := PollMailBody(body, true); got != want {
		t.Errorf("listener body = %q; want %q", got, want)
	}
	part := gmailPart{MimeType: "text/html"}
	part.Body.Data = base64.RawURLEncoding.EncodeToString([]byte(body + `<blockquote><table><tr><td>Old</td><td>invoice</td></tr></table></blockquote>`))
	got, err := authoredBody(part, 32000)
	if err != nil || got != want {
		t.Errorf("authored body = %q, err=%v; want %q", got, err, want)
	}
}

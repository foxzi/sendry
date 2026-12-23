package blocks

import "testing"

// The head (title, Outlook settings) is not part of the text version.
func TestPlainTextSkipsHead(t *testing.T) {
	src := "<html><head><title>{{.Subject}}</title><xml><o:PixelsPerInch>96</o:PixelsPerInch></xml></head><body><header>Hi</header>\n<p>{{Name}} &amp; co</p></body></html>"
	if got := PlainText(src); got != "Hi\n{{Name}} & co" {
		t.Errorf("text: %q", got)
	}
}

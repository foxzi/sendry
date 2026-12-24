package blocks

import (
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

// The head (title, Outlook settings) is not part of the text version.
func TestPlainTextSkipsHead(t *testing.T) {
	src := "<html><head><title>{{.Subject}}</title><xml><o:PixelsPerInch>96</o:PixelsPerInch></xml></head><body><header>Hi</header>\n<p>{{Name}} &amp; co</p></body></html>"
	if got := PlainText(src); got != "Hi\n{{Name}} & co" {
		t.Errorf("text: %q", got)
	}
}

// Gmail applies styles only from the head, so the blocks' styles go there.
func TestAssembleMovesStylesToHead(t *testing.T) {
	const style = "<style>\r\n  @media only screen and (max-width:480px){ .a{ font-size:14px!important; } }\r\n</style>"
	const mso = "<!--[if mso]><style>.m{color:red}</style><![endif]-->"
	const dynamic = "<style>.d{color:{{.Color}}}</style>"
	got, err := Assemble([]models.TemplateSection{
		{HTML: style + "\r\n<tr><td class=\"a\">One</td></tr>", Condition: "Show"},
		{HTML: style + "\n<tr><td>Two</td></tr>", Background: "#ffffff"},
		{HTML: "<tr><td>" + mso + dynamic + "Three</td></tr>"},
	}, WrapperOpts{})
	if err != nil {
		t.Fatal(err)
	}
	head, body, ok := strings.Cut(got, "</head>")
	if !ok {
		t.Fatal("no head")
	}
	if n := strings.Count(head, style); n != 1 {
		t.Errorf("style in the head %d times, want 1", n)
	}
	if strings.Contains(body, ".a{") {
		t.Error("style left in the body")
	}
	for _, want := range []string{mso, dynamic, "{{if .Show}}\n<tr><td class=\"a\">One</td></tr>", "Two"} {
		if !strings.Contains(body, want) {
			t.Errorf("body has no %q", want)
		}
	}
	// The block overrides the wrapper, so its style comes after.
	if strings.Index(head, style) < strings.Index(head, ".email-container") {
		t.Error("the block style is before the wrapper style")
	}
}

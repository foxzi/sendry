package template

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRenderOutputIsBounded(t *testing.T) {
	for _, render := range []func() error{
		func() error {
			_, err := RenderHTML("h", "{{range $i := .n}}"+strings.Repeat("x", 1000)+"{{end}}", map[string]any{"n": make([]any, 5000)})
			return err
		},
		func() error {
			_, err := RenderText("t", "{{range .n}}"+strings.Repeat("x", 1000)+"{{end}}", map[string]any{"n": make([]any, 5000)})
			return err
		},
	} {
		if err := render(); !errors.Is(err, ErrOutputTooLarge) {
			t.Errorf("want ErrOutputTooLarge, got %v", err)
		}
	}
	if out, err := RenderText("t", "ok {{.a}}", map[string]any{"a": 1}); err != nil || out != "ok 1" {
		t.Errorf("small render: %q %v", out, err)
	}
}

func TestCheckComplexity(t *testing.T) {
	bad := []string{
		"{{range 30000000}}x{{end}}",
		"{{ range $i := 2000000000 }}{{end}}",
		"{{range (5)}}{{end}}",
		`{{define "a"}}{{template "a"}}{{end}}`,
		`{{block "a" .}}x{{end}}`,
		strings.Repeat("{{range .a}}", 4) + strings.Repeat("{{end}}", 4),
		strings.Repeat("{{if .a}}", 21) + strings.Repeat("{{end}}", 21),
	}
	for _, src := range bad {
		if err := CheckComplexity(src); err == nil {
			t.Errorf("accepted %.40q", src)
		}
	}
	good := []string{
		"{{range .items}}{{.title}}{{end}}",
		"{{range $i, $x := .items}}{{if $x}}{{range .sub}}{{.}}{{end}}{{end}}{{end}}",
		"{{if .a}}x{{else if .b}}y{{else}}z{{end}} {{range .a}}{{end}}{{range .b}}{{end}}{{range .c}}{{end}}{{range .d}}{{end}}",
	}
	for _, src := range good {
		if err := CheckComplexity(src); err != nil {
			t.Errorf("rejected %.40q: %v", src, err)
		}
	}
}

func TestAnalyzableIsFast(t *testing.T) {
	deep := strings.Repeat("{{range a}}", 2000) + strings.Repeat("{{end}}", 2000)
	start := time.Now()
	if err := Analyzable(deep); err == nil {
		t.Error("deep nesting accepted")
	}
	if err := Analyzable(strings.Repeat("x", MaxAnalyzeBytes+1)); err == nil {
		t.Error("oversize accepted")
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("took %v", d)
	}
}

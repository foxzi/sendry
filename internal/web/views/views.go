package views

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/stats"
)

//go:embed *.html
var templatesFS embed.FS

// Standalone templates that don't use the layout
var standaloneTemplates = map[string]bool{
	"login": true,
}

// Template functions
var funcs = template.FuncMap{
	"navSection": navSection,
	"add":        func(a, b int) int { return a + b },
	// dict builds a map from key, value pairs, to pass several values to a template
	"dict": func(kv ...any) (map[string]any, error) {
		if len(kv)%2 != 0 {
			return nil, fmt.Errorf("dict: odd number of arguments")
		}
		m := make(map[string]any, len(kv)/2)
		for i := 0; i < len(kv); i += 2 {
			k, ok := kv[i].(string)
			if !ok {
				return nil, fmt.Errorf("dict: key %v is not a string", kv[i])
			}
			m[k] = kv[i+1]
		}
		return m, nil
	},
	// waitHours is a wait in minutes as whole hours
	"waitHours": func(minutes int) int { return minutes / 60 },
	"sub":       func(a, b int) int { return a - b },
	// pct is the share of a in b, percent; 0 when b is empty
	"pct": func(a, b int) float64 {
		if b <= 0 {
			return 0
		}
		return float64(a) * 100 / float64(b)
	},
	// slice cuts by characters: a cut by bytes breaks a Cyrillic letter in two
	"slice": func(s string, start, end int) string {
		r := []rune(s)
		if start >= len(r) {
			return ""
		}
		if end > len(r) {
			end = len(r)
		}
		return string(r[start:end])
	},
	// truncate shortens s to max characters and marks the cut
	"truncate": func(s string, max int) string {
		r := []rune(s)
		if len(r) <= max {
			return s
		}
		return strings.TrimSpace(string(r[:max])) + "..."
	},
	"toJSON": func(v any) template.JS {
		b, err := json.Marshal(v)
		if err != nil {
			return template.JS("null")
		}
		s := strings.ReplaceAll(string(b), "</", `<\/`)
		return template.JS(s)
	},
	// softBreaks escapes s and allows line breaks after commas, so compact
	// JSON wraps between fields instead of in the middle of a key.
	"softBreaks": func(s string) template.HTML {
		return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(s), ",", ",<wbr>"))
	},
	// emailBreak escapes an address and lets it wrap before the "@",
	// so a narrow column shows "name" / "@domain" instead of a cut domain.
	"emailBreak": func(s string) template.HTML {
		return template.HTML(strings.ReplaceAll(template.HTMLEscapeString(s), "@", "<wbr>@"))
	},
	// jsonList decodes a JSON string array stored in a text column;
	// anything else comes back as a single item.
	"jsonList": func(s string) []string {
		var list []string
		if err := json.Unmarshal([]byte(s), &list); err != nil {
			return []string{s}
		}
		return list
	},
	"errorType":   stats.ClassifyError,
	"currentYear": func() int { return time.Now().Year() },
	// fmtTime is replaced for each time zone, see Engine.inZone
	"fmtTime": formatTime(nil),
	// joinList joins a list of addresses with commas; other values print as is
	"joinList": func(v any) string {
		if l, ok := v.([]string); ok {
			return strings.Join(l, ", ")
		}
		return fmt.Sprint(v)
	},
}

// formatTime returns the template function that prints a timestamp in loc with
// a Go layout; zero times print empty. When the viewer's zone is not known (nil)
// it prints UTC, marked as such, in a <time> that app.js converts.
func formatTime(loc *time.Location) func(v any, layout string) any {
	return func(v any, layout string) any {
		var t time.Time
		switch x := v.(type) {
		case time.Time:
			t = x
		case *time.Time:
			if x != nil {
				t = *x
			}
		}
		if t.IsZero() {
			return ""
		}
		if loc != nil {
			return t.In(loc).Format(layout)
		}
		t = t.UTC()
		text := t.Format(layout)
		if strings.Contains(layout, "15:04") {
			text += " UTC"
		}
		return template.HTML(fmt.Sprintf(`<time class="local-time" datetime="%s" data-format="%s">%s</time>`,
			t.Format(time.RFC3339), template.HTMLEscapeString(layout), text))
	}
}

// Engine keeps the parsed pages and never executes them: a page is cloned for
// each time zone it is shown in, because template functions are set per template.
type Engine struct {
	templates  map[string]*template.Template
	standalone map[string]*template.Template

	mu    sync.Mutex
	zoned map[zonedPage]*template.Template
}

type zonedPage struct{ page, zone string }

// inZone returns the page with its times in loc (nil = not known)
func (e *Engine) inZone(name string, page *template.Template, loc *time.Location) (*template.Template, error) {
	key := zonedPage{page: name}
	if loc != nil {
		key.zone = loc.String()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if tmpl, ok := e.zoned[key]; ok {
		return tmpl, nil
	}
	tmpl, err := page.Clone()
	if err != nil {
		return nil, err
	}
	tmpl.Funcs(template.FuncMap{"fmtTime": formatTime(loc)})
	e.zoned[key] = tmpl
	return tmpl, nil
}

func New() (*Engine, error) {
	e := &Engine{
		templates:  make(map[string]*template.Template),
		standalone: make(map[string]*template.Template),
		zoned:      make(map[zonedPage]*template.Template),
	}

	// Parse layout with functions
	layoutTmpl, err := template.New("layout.html").Funcs(funcs).ParseFS(templatesFS, "layout.html")
	if err != nil {
		return nil, err
	}

	// Files starting with "_" hold shared definitions: they are parsed into the
	// layout set (so every page sees them) and are not pages themselves.
	if _, err := layoutTmpl.ParseFS(templatesFS, "_*.html"); err != nil {
		return nil, err
	}

	// Parse each page template
	entries, err := fs.ReadDir(templatesFS, ".")
	if err != nil {
		return nil, err
	}

	for _, entry := range entries {
		if entry.IsDir() || entry.Name() == "layout.html" || strings.HasPrefix(entry.Name(), "_") {
			continue
		}

		name := entry.Name()
		baseName := name[:len(name)-len(filepath.Ext(name))]

		// Check if standalone template
		if standaloneTemplates[baseName] {
			tmpl, err := template.New(name).Funcs(funcs).ParseFS(templatesFS, name)
			if err != nil {
				return nil, err
			}
			e.standalone[baseName] = tmpl
			continue
		}

		// Clone layout and parse page template
		tmpl, err := layoutTmpl.Clone()
		if err != nil {
			return nil, err
		}

		_, err = tmpl.ParseFS(templatesFS, name)
		if err != nil {
			return nil, err
		}

		e.templates[baseName] = tmpl
	}

	return e, nil
}

// Render renders a page for a viewer whose time zone is not known
func (e *Engine) Render(w io.Writer, name string, data any) error {
	return e.RenderIn(w, name, data, nil)
}

// RenderIn renders a page with its times in loc
func (e *Engine) RenderIn(w io.Writer, name string, data any, loc *time.Location) error {
	page, ok := e.standalone[name]
	if !ok {
		page, ok = e.templates[name]
	}
	if !ok {
		return fmt.Errorf("unknown page %q", name)
	}
	tmpl, err := e.inZone(name, page, loc)
	if err != nil {
		return err
	}
	return tmpl.Execute(w, data)
}

// navSection maps a page's Active value to its navigation section id.
// Unknown or non-string values return an empty string.
func navSection(v any) string {
	active, _ := v.(string)
	switch active {
	case "dashboard":
		return "overview"
	case "campaigns", "jobs":
		return "campaigns"
	case "templates", "blocks", "media", "variables":
		return "templates"
	case "recipients":
		return "audience"
	case "sends":
		return "sends"
	case "servers", "queue", "domains", "dkim", "monitoring", "test_email":
		return "infra"
	case "settings", "users", "apikeys", "mcptokens_admin", "tracking", "audit":
		return "admin"
	}
	return ""
}

package blocks

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"strings"

	"github.com/foxzi/sendry/internal/web/models"
	emailtpl "github.com/foxzi/sendry/internal/web/template"
)

// ErrNoVersionBlocks is returned by Restore for a version of a builder template
// saved before versions kept the blocks: only its assembled HTML is known.
var ErrNoVersionBlocks = errors.New("the version has no saved blocks")

// Build puts the sections into the builder template t and assembles its HTML
// and text from them the way they are stored and sent: wrapped, validated and
// with upload and static addresses made absolute. The container settings are
// taken from t. The panel, the rebuild after a wrapper change and the MCP
// tools all go through it.
func Build(t *models.Template, sections []models.TemplateSection, publicURL, publicUploadURL string) error {
	html, err := Assemble(sections, wrapperOptsOf(t))
	if err != nil {
		return err
	}
	if err := emailtpl.ValidateHTML("builder", html); err != nil {
		return fmt.Errorf("The email HTML is not a valid template: %v", err)
	}
	raw, err := json.Marshal(sections)
	if err != nil {
		return err
	}
	t.Sections = string(raw)
	t.UseBlocks = true
	t.HTML = emailtpl.AbsoluteURLs(html, publicURL, publicUploadURL)
	t.Text = PlainText(t.HTML)
	return nil
}

// Assemble builds the template HTML from its sections: each section
// in its shell, gaps between them, {{if}} around conditional ones, all inside
// the email wrapper.
func Assemble(sections []models.TemplateSection, opts WrapperOpts) (string, error) {
	if len(sections) == 0 {
		return "", nil
	}
	var sb strings.Builder
	for i, sec := range sections {
		cond := strings.TrimSpace(sec.Condition)
		if cond != "" {
			sb.WriteString(fmt.Sprintf("{{if .%s}}\n", cond))
		}
		sb.WriteString(WrapShell(sec.HTML, sec.BorderRadius, sec.PaddingV, sec.PaddingH, sec.Background))
		sb.WriteString("\n")
		if i < len(sections)-1 && sec.GapHeight > 0 {
			sb.WriteString(spacerRow(sec.GapHeight, sec.GapColor))
			sb.WriteString("\n")
		}
		if cond != "" {
			sb.WriteString("{{end}}\n")
		}
	}
	return ApplyWrapper(sb.String(), opts)
}

// ParseSections decodes the sections JSON of a template and normalises the
// values the same way the builder form limits them. Sections with empty HTML
// are dropped.
func ParseSections(raw string) ([]models.TemplateSection, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var in []models.TemplateSection
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, err
	}
	out := make([]models.TemplateSection, 0, len(in))
	for _, sec := range in {
		if strings.TrimSpace(sec.HTML) == "" {
			continue
		}
		sec.Name = strings.TrimSpace(sec.Name)
		sec.BorderRadius = clampInt(sec.BorderRadius, 0, 64)
		sec.PaddingV = clampInt(sec.PaddingV, 0, 200)
		sec.PaddingH = clampInt(sec.PaddingH, 0, 200)
		sec.GapHeight = clampInt(sec.GapHeight, 0, 200)
		sec.Background = strings.TrimSpace(sec.Background)
		sec.GapColor = strings.TrimSpace(sec.GapColor)
		sec.Condition = sanitizeIdentifier(sec.Condition)
		out = append(out, sec)
	}
	return out, nil
}

func clampInt(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

// Restore puts the content of the saved version v into t: subject, preheader,
// variables and the blocks with the container settings, from which the HTML is
// assembled again, or the HTML and text of a plain-HTML version. The name,
// folder and description stay.
func Restore(t *models.Template, v *models.TemplateVersion, publicURL, publicUploadURL string) error {
	sections, err := ParseSections(v.Sections)
	if err != nil {
		return fmt.Errorf("sections of version %d: %w", v.Version, err)
	}
	if len(sections) == 0 && t.HasSections() {
		return ErrNoVersionBlocks
	}
	r := *t
	r.Subject, r.Preheader, r.Variables = v.Subject, v.Preheader, v.Variables
	if len(sections) == 0 {
		r.HTML, r.Text = v.HTML, v.Text
	} else {
		if v.Container != "" {
			var c models.TemplateContainer
			if err := json.Unmarshal([]byte(v.Container), &c); err != nil {
				return fmt.Errorf("container of version %d: %w", v.Version, err)
			}
			r.SetContainer(c)
		}
		if err := Build(&r, sections, publicURL, publicUploadURL); err != nil {
			return err
		}
	}
	*t = r
	return nil
}

func wrapperOptsOf(t *models.Template) WrapperOpts {
	return WrapperOpts{
		Radius:       t.ContainerRadius,
		RadiusTop:    t.ContainerRadiusTop,
		RadiusBottom: t.ContainerRadiusBottom,
		Transparent:  t.ContainerTransparent,
		Width:        t.ContainerWidth,
		PaddingV:     t.ContainerPaddingV,
		PaddingH:     t.ContainerPaddingH,
		PageBG:       t.PageBackground,
	}
}

func WrapShell(inner string, radius, padV, padH int, background string) string {
	return wrapShellCorners(inner, radius, padV, padH, background, 0, 0)
}

func wrapShellCorners(inner string, radius, padV, padH int, background string, topInherit, bottomInherit int) string {
	bg := strings.TrimSpace(background)
	if bg == "" && (radius > 0 || topInherit > 0 || bottomInherit > 0) {
		bg = "#FEFFFE"
	}
	if radius <= 0 && padV <= 0 && padH <= 0 && bg == "" && topInherit <= 0 && bottomInherit <= 0 {
		return inner
	}
	if padV < 0 {
		padV = 0
	}
	if padH < 0 {
		padH = 0
	}
	tableStyles := []string{"width:100%", "border-collapse:separate"}
	if radius > 0 {
		tableStyles = append(tableStyles, fmt.Sprintf("border-radius:%dpx", radius), "overflow:hidden")
	} else if topInherit > 0 || bottomInherit > 0 {
		tl, tr, br, bl := topInherit, topInherit, bottomInherit, bottomInherit
		tableStyles = append(tableStyles, fmt.Sprintf("border-radius:%dpx %dpx %dpx %dpx", tl, tr, br, bl), "overflow:hidden")
	} else {
		tableStyles = append(tableStyles, "border-radius:0")
	}
	if bg != "" {
		tableStyles = append(tableStyles, "background-color:"+bg)
	}
	tableStyle := strings.Join(tableStyles, ";") + ";"
	contentTdStyle := fmt.Sprintf("padding:%dpx %dpx;", padV, padH)
	trimmed := strings.TrimLeft(inner, " \t\r\n")
	if strings.HasPrefix(strings.ToLower(trimmed), "<table") {
		return fmt.Sprintf(
			`<tr><td style="padding:0;"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="%s"><tr><td style="%s">%s</td></tr></table></td></tr>`,
			tableStyle, contentTdStyle, inner,
		)
	}
	return fmt.Sprintf(
		`<tr><td style="padding:0;"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="%s"><tr><td style="%s"><table role="presentation" width="100%%" cellpadding="0" cellspacing="0" border="0" style="border-collapse:collapse;width:100%%;">%s</table></td></tr></table></td></tr>`,
		tableStyle, contentTdStyle, inner,
	)
}

type WrapperOpts struct {
	Radius       int
	RadiusTop    int // overrides Radius for TL+TR when > 0
	RadiusBottom int // overrides Radius for BL+BR when > 0
	Transparent  bool
	Width        int
	PaddingV     int
	PaddingH     int
	PageBG       string
}

func ApplyWrapper(inner string, opts WrapperOpts) (string, error) {
	wrapper, err := GetWrapper()
	if err != nil {
		return "", fmt.Errorf("load wrapper: %w", err)
	}
	radius := opts.Radius
	if radius < 0 {
		radius = 0
	}
	width := opts.Width
	if width <= 0 {
		width = 600
	}
	padV := opts.PaddingV
	if padV < 0 {
		padV = 0
	}
	padH := opts.PaddingH
	if padH < 0 {
		padH = 0
	}
	pageBG := strings.TrimSpace(opts.PageBG)
	if pageBG == "" {
		pageBG = "#F5F5F5"
	}
	containerBG := "#FEFFFE"
	if opts.Transparent {
		containerBG = "transparent"
	}
	top := opts.RadiusTop
	if top <= 0 {
		top = radius
	}
	bottom := opts.RadiusBottom
	if bottom <= 0 {
		bottom = radius
	}
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_RADIUS}}", fmt.Sprintf("%dpx %dpx %dpx %dpx", top, top, bottom, bottom))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_WIDTH}}", fmt.Sprintf("%d", width))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_PADDING_V}}", fmt.Sprintf("%d", padV))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_PADDING_H}}", fmt.Sprintf("%d", padH))
	wrapper = strings.ReplaceAll(wrapper, "{{CONTAINER_BG}}", containerBG)
	wrapper = strings.ReplaceAll(wrapper, "{{PAGE_BG}}", pageBG)
	inner, styles := extractStyles(inner)
	if idx := strings.Index(wrapper, "</head>"); idx != -1 && styles != "" {
		wrapper = wrapper[:idx] + styles + wrapper[idx:]
	}
	const placeholder = "{{BLOCKS}}"
	if idx := strings.Index(wrapper, placeholder); idx != -1 {
		return wrapper[:idx] + inner + wrapper[idx+len(placeholder):], nil
	}
	return inner, nil
}

// styleRE finds <style> elements. Comments are matched first, so that a style
// inside an Outlook conditional comment stays part of the comment.
var styleRE = regexp.MustCompile(`(?is)<!--.*?-->|<style\b[^>]*>.*?</style\s*>[ \t]*(?:\r?\n)?`)

// extractStyles takes the <style> elements of the blocks out of the body, for
// the head of the email: Gmail ignores styles in the body. Repeated ones are
// kept once. A style with template actions stays where it is: its variables
// may exist only there, for example inside {{range}}.
func extractStyles(inner string) (rest, styles string) {
	var sb strings.Builder
	seen := map[string]bool{}
	rest = styleRE.ReplaceAllStringFunc(inner, func(m string) string {
		if strings.HasPrefix(m, "<!--") || strings.Contains(m, "{{") {
			return m
		}
		style := strings.TrimSpace(m)
		if !seen[style] {
			seen[style] = true
			sb.WriteString("  " + style + "\n")
		}
		return ""
	})
	return rest, sb.String()
}

func spacerRow(height int, color string) string {
	c := strings.TrimSpace(color)
	bgAttr := ""
	bgInline := ""
	if c != "" {
		safe := html.EscapeString(c)
		bgAttr = ` bgcolor="` + safe + `"`
		bgInline = "background-color:" + safe + ";"
	}
	return fmt.Sprintf(
		`<tr><td height="%d"%s style="font-size:0;line-height:0;height:%dpx;%s">&nbsp;</td></tr>`,
		height, bgAttr, height, bgInline,
	)
}

// PlainText makes the text version of an email from its HTML. The head is left
// out: its title and Outlook settings are not part of the letter.
func PlainText(s string) string {
	s = removeTagBlock(s, "head")
	s = removeTagBlock(s, "script")
	s = removeTagBlock(s, "style")

	var b strings.Builder
	inTag := false
	for _, r := range s {
		switch {
		case r == '<':
			inTag = true
		case r == '>':
			inTag = false
		case !inTag:
			b.WriteRune(r)
		}
	}
	result := html.UnescapeString(b.String())
	result = strings.ReplaceAll(result, " ", " ")

	lines := strings.Split(result, "\n")
	var cleaned []string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			cleaned = append(cleaned, trimmed)
		}
	}
	return strings.Join(cleaned, "\n")
}

func removeTagBlock(s, tagName string) string {
	lower := strings.ToLower(s)
	openTag := "<" + tagName
	closeTag := "</" + tagName

	for {
		start := strings.Index(lower, openTag)
		if start == -1 {
			break
		}
		afterOpen := start + len(openTag)
		if afterOpen < len(lower) && lower[afterOpen] != ' ' && lower[afterOpen] != '>' && lower[afterOpen] != '\t' && lower[afterOpen] != '\n' {
			lower = lower[:start] + strings.Repeat("x", len(openTag)) + lower[afterOpen:]
			continue
		}
		end := strings.Index(lower[start:], closeTag)
		if end == -1 {
			s = s[:start]
			break
		}
		endAbs := start + end
		closeEnd := strings.Index(lower[endAbs:], ">")
		if closeEnd == -1 {
			s = s[:start]
			break
		}
		cutEnd := endAbs + closeEnd + 1
		s = s[:start] + s[cutEnd:]
		lower = strings.ToLower(s)
	}
	return s
}

var identifierRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func sanitizeIdentifier(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || !identifierRE.MatchString(s) {
		return ""
	}
	return s
}

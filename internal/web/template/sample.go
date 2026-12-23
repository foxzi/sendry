package template

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// RenderParts renders the subject, preheader, HTML and text of an email with
// data and puts the preheader into the HTML. It sends nothing: used by test
// sends, the preview and the MCP server.
func RenderParts(subjectSrc, preheaderSrc, htmlSrc, textSrc string, data map[string]any) (subject, html, text string, err error) {
	if subject, err = RenderText("subject", subjectSrc, data); err != nil {
		return "", "", "", fmt.Errorf("render subject: %w", err)
	}
	if html, err = RenderHTML("body", htmlSrc, data); err != nil {
		return "", "", "", fmt.Errorf("render HTML: %w", err)
	}
	preheader, err := RenderText("preheader", preheaderSrc, data)
	if err != nil {
		return "", "", "", fmt.Errorf("render preheader: %w", err)
	}
	if text, err = RenderText("text", textSrc, data); err != nil {
		return "", "", "", fmt.Errorf("render text: %w", err)
	}
	return subject, InsertPreheader(html, preheader), text, nil
}

// BuildSampleData makes sample values for every variable the body uses.
func BuildSampleData(body string) map[string]any {
	out := map[string]any{}
	collectIntoMap(body, out)
	return out
}

const (
	identPat     = `[A-Za-z_][A-Za-z0-9_]*`
	identPathPat = identPat + `(?:\.` + identPat + `)*`
)

var (
	templateIfRE  = regexp.MustCompile(`\{\{\s*if\s+\.?(` + identPathPat + `)\s*\}\}`)
	templateVarRE = regexp.MustCompile(`\{\{\s*\.?(` + identPathPat + `)\s*\}\}`)
)

var templateReservedKeywords = map[string]bool{
	"end": true, "else": true, "with": true, "range": true,
	"if": true, "block": true, "define": true, "template": true,
}

func setNestedKey(out map[string]any, path string, value any) {
	parts := strings.Split(path, ".")
	cur := out
	for i, p := range parts {
		if i == len(parts)-1 {
			if _, exists := cur[p]; !exists {
				cur[p] = value
			}
			return
		}
		if _, isList := cur[p].([]any); isList {
			return
		}
		next, ok := cur[p].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[p] = next
		}
		cur = next
	}
}

func collectIntoMap(body string, out map[string]any) {
	stripped := stripTopLevelRanges(body, out)
	conds := conditions(stripped)
	// A value the template compares with something shows a real branch, not
	// the one for an unknown value.
	for _, c := range conds {
		for _, m := range compareRE.FindAllStringSubmatch(c, -1) {
			setNestedKey(out, m[1], literal(m[2]))
		}
	}
	for _, m := range templateIfRE.FindAllStringSubmatch(stripped, -1) {
		name := m[1]
		if templateReservedKeywords[name] {
			continue
		}
		setNestedKey(out, name, sampleValueFor(lastSegment(name)))
	}
	for _, m := range templateVarRE.FindAllStringSubmatch(stripped, -1) {
		name := m[1]
		if templateReservedKeywords[name] {
			continue
		}
		setNestedKey(out, name, sampleValueFor(lastSegment(name)))
	} // Variables that only stand inside a longer condition: {{if not .A}},
	// {{if or .B .C}}, {{else if .D}}. A negated one is false, so its branch shows.
	for _, c := range conds {
		c = stringLitRE.ReplaceAllString(c, `""`)
		for _, m := range negatedRE.FindAllStringSubmatch(c, -1) {
			setNestedKey(out, m[1], false)
		}
		for _, m := range condVarRE.FindAllStringSubmatch(c, -1) {
			setNestedKey(out, m[1], sampleValueFor(lastSegment(m[1])))
		}
	}
}

const literalPat = `"(?:[^"\\]|\\.)*"|-?\d+(?:\.\d+)?\b`

var (
	conditionRE = regexp.MustCompile(`\{\{-?\s*(?:else\s+)?(?:if|with)\s+([\s\S]*?)\s*-?\}\}`)
	compareRE   = regexp.MustCompile(`\b(?:eq|ne|lt|le|gt|ge)\s+\.(` + identPathPat + `)\s+(` + literalPat + `)`)
	equalRE     = regexp.MustCompile(`\b(?:eq|ne)\s+(?:\$` + identPat + `)?\.(` + identPathPat + `)((?:\s+(?:` + literalPat + `))+)`)
	literalRE   = regexp.MustCompile(literalPat)
	stringLitRE = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	negatedRE   = regexp.MustCompile(`\bnot\s+\.(` + identPathPat + `)`)
	condVarRE   = regexp.MustCompile(`(?:^|[\s(])\.(` + identPathPat + `)`)
)

// conditions returns the expressions of the {{if}} and {{with}} actions of
// body, {{else if}} included.
func conditions(body string) []string {
	var out []string
	for _, m := range conditionRE.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1])
	}
	return out
}

// literal is the value of a string or number constant of a template.
func literal(src string) any {
	if s, err := strconv.Unquote(src); err == nil {
		return s
	}
	if n, err := strconv.Atoi(src); err == nil {
		return n
	}
	f, _ := strconv.ParseFloat(src, 64)
	return f
}

// ComparedValues lists, by variable, the constants the parts compare it with
// in conditions: {{if eq .State "paid"}} gives State: paid. A field of a list
// element goes by its own name. Linear in the size of the parts.
func ComparedValues(parts ...string) map[string][]string {
	out := map[string][]string{}
	for _, p := range parts {
		for _, c := range conditions(p) {
			for _, m := range equalRE.FindAllStringSubmatch(c, -1) {
				for _, l := range literalRE.FindAllString(m[2], -1) {
					if v := fmt.Sprint(literal(l)); !slices.Contains(out[m[1]], v) {
						out[m[1]] = append(out[m[1]], v)
					}
				}
			}
		}
	}
	return out
}

func stripTopLevelRanges(body string, out map[string]any) string {
	var sb strings.Builder
	i := 0
	for i < len(body) {
		idx := strings.Index(body[i:], "{{")
		if idx < 0 {
			sb.WriteString(body[i:])
			break
		}
		idx += i
		sb.WriteString(body[i:idx])
		end := strings.Index(body[idx:], "}}")
		if end < 0 {
			sb.WriteString(body[idx:])
			break
		}
		end += idx + 2
		action := body[idx:end]
		rmatch := topRangeStart.FindStringSubmatch(action)
		if rmatch == nil {
			sb.WriteString(action)
			i = end
			continue
		}
		elemVar := rmatch[2]
		if elemVar == "" {
			elemVar = rmatch[1]
		}
		listName := rmatch[3]
		bodyStart := end
		bodyEnd, blockEnd := findMatchingEnd(body, bodyStart)
		if bodyEnd < 0 {
			sb.WriteString(action)
			i = end
			continue
		}
		inner := body[bodyStart:bodyEnd]
		element := map[string]any{}
		if elemVar != "" {
			collectIntoMap(rewriteRangeVar(inner, elemVar), element)
			collectVarFields(inner, elemVar, element)
		} else {
			collectIntoMap(inner, element)
		}
		if len(element) == 0 && elemVar != "" && usesBareVar(inner, elemVar) {
			setNestedKey(out, listName, []any{sampleValueFor(lastSegment(listName))})
		} else {
			setNestedKey(out, listName, []any{element})
		}
		i = blockEnd
	}
	return sb.String()
}

var topRangeStart = regexp.MustCompile(`^\{\{\s*range\s+(?:\$(` + identPat + `)\s*(?:,\s*\$(` + identPat + `)\s*)?:=\s*)?\.?(` + identPathPat + `)\s*\}\}$`)

var (
	templateActionRE  = regexp.MustCompile(`\{\{[\s\S]*?\}\}`)
	templateKeywordRE = regexp.MustCompile(`^\{\{-?\s*([a-z]+)\b`)
	templateVarDotRE  = regexp.MustCompile(`\$(` + identPat + `)\.`)
	templateVarRefRE  = regexp.MustCompile(`\$(` + identPat + `)\.(` + identPathPat + `)`)
	templateBareVarRE = regexp.MustCompile(`\{\{\s*\$(` + identPat + `)\s*\}\}`)
)

func rewriteRangeVar(body, name string) string {
	var rebinds []bool
	return templateActionRE.ReplaceAllStringFunc(body, func(action string) string {
		out := action
		if !slices.Contains(rebinds, true) {
			out = templateVarDotRE.ReplaceAllStringFunc(action, func(ref string) string {
				if ref[1:len(ref)-1] == name {
					return "."
				}
				return ref
			})
		}
		var kw string
		if m := templateKeywordRE.FindStringSubmatch(action); m != nil {
			kw = m[1]
		}
		switch kw {
		case "range", "with":
			rebinds = append(rebinds, true)
		case "if", "block", "define":
			rebinds = append(rebinds, false)
		case "end":
			if len(rebinds) > 0 {
				rebinds = rebinds[:len(rebinds)-1]
			}
		}
		return out
	})
}

func collectVarFields(body, name string, out map[string]any) {
	for _, action := range templateActionRE.FindAllString(body, -1) {
		for _, m := range templateVarRefRE.FindAllStringSubmatch(action, -1) {
			if m[1] == name {
				setNestedKey(out, m[2], sampleValueFor(lastSegment(m[2])))
			}
		}
	}
}

func usesBareVar(body, name string) bool {
	for _, m := range templateBareVarRE.FindAllStringSubmatch(body, -1) {
		if m[1] == name {
			return true
		}
	}
	return false
}

var (
	blockOpenRE  = regexp.MustCompile(`\{\{\s*(range|if|with|block|define)\b[^}]*\}\}`)
	blockCloseRE = regexp.MustCompile(`\{\{\s*end\s*\}\}`)
)

func findMatchingEnd(body string, start int) (int, int) {
	depth := 1
	pos := start
	for pos < len(body) {
		nextOpen := blockOpenRE.FindStringIndex(body[pos:])
		nextClose := blockCloseRE.FindStringIndex(body[pos:])
		if nextClose == nil {
			return -1, -1
		}
		if nextOpen != nil && nextOpen[0] < nextClose[0] {
			depth++
			pos += nextOpen[1]
			continue
		}
		depth--
		if depth == 0 {
			return pos + nextClose[0], pos + nextClose[1]
		}
		pos += nextClose[1]
	}
	return -1, -1
}

func lastSegment(path string) string {
	if i := strings.LastIndex(path, "."); i >= 0 {
		return path[i+1:]
	}
	return path
}

func sampleValueFor(name string) string {
	low := strings.ToLower(name)
	switch {
	case strings.Contains(low, "email"):
		return "user@example.com"
	case strings.Contains(low, "url") || strings.Contains(low, "link"):
		return "https://example.com"
	case strings.Contains(low, "phone"):
		return "+7 999 123-45-67"
	case strings.Contains(low, "year"):
		return "2026"
	case strings.Contains(low, "date"):
		return "2026-01-01"
	case strings.Contains(low, "price") || strings.Contains(low, "amount") || strings.Contains(low, "total") || strings.Contains(low, "sum"):
		return "100"
	case strings.Contains(low, "percent"):
		return "10%"
	case strings.Contains(low, "quantity") || strings.Contains(low, "count"):
		return "1"
	case strings.Contains(low, "number") || strings.HasSuffix(low, "id"):
		return "12345"
	case strings.Contains(low, "name"):
		return "Sample " + name
	}
	return "Sample " + name
}

package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/audit"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// auditValue is a value shown in the audit log. Key, when set, is the
// translation key of Text.
type auditValue struct {
	Text string
	Key  string
	URL  string
	Time time.Time // set when the value is a timestamp; shown instead of Text
}

// auditRow is a "label: value" line; Param is the part of the label that is
// not translated (the name of a variable).
type auditRow struct {
	Key    string
	Param  string
	Values []auditValue
}

// auditChange is a changed field with its values before and after
type auditChange struct {
	Key   string
	Param string
	Old   auditValue
	New   auditValue
}

// auditLine is a line of the full JSON. Mark is "old" or "new" when the line
// holds a changed value.
type auditLine struct {
	Text string
	Mark string
}

// auditView is an audit entry prepared for the page
type auditView struct {
	models.AuditLogEntry
	Name     string // of the object, "" when not known
	ShortID  string // of the object, shown when it has no name
	URL      string // of the object, "" when it is gone or has no page
	ViaMCP   bool
	MCPToken string
	Rows     []auditRow
	Changes  []auditChange
	NoChange bool        // saved with the same values
	DiffURL  string      // comparison of two template versions
	Raw      []auditLine // the whole entry as indented JSON
}

// auditIDFields are the details that hold IDs of other objects
var auditIDFields = map[string]string{
	"job_id": "job", "campaign_id": "campaign", "list_id": "recipient_list", "template_ids": "template", "smtp_id": "smtp_server",
}

// auditHidden are the details shown in another way or only in the full entry
var auditHidden = map[string]bool{
	"changes": true, "token": true, "token_id": true, "variant_id": true, "owner_id": true, "ui": true,
}

var auditPairRE = regexp.MustCompile(`(?:^| )([a-z_]+)=`)

// parseAuditDetails reads the details of an entry: a JSON object or one of the
// texts written by older code ("email=a@b.c fields=name,tags", "from <id>").
func parseAuditDetails(entry models.AuditLogEntry) map[string]any {
	raw := strings.TrimSpace(entry.Details)
	if raw == "" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err == nil {
		return m
	}
	if id, ok := strings.CutPrefix(raw, "from "); ok && entry.Action == "copy" {
		return map[string]any{"copied_from": id}
	}
	if entry.Action == "login" {
		return map[string]any{"method": raw}
	}
	idx := auditPairRE.FindAllStringSubmatchIndex(raw, -1)
	if len(idx) == 0 || idx[0][0] != 0 {
		return map[string]any{"note": raw}
	}
	m = map[string]any{}
	for i, p := range idx {
		end := len(raw)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		key, value := raw[p[2]:p[3]], raw[p[1]:end]
		if key == "fields" {
			list := []any{}
			for _, f := range strings.Split(value, ",") {
				list = append(list, f)
			}
			m[key] = list
			continue
		}
		m[key] = value
	}
	return m
}

// auditIDType is the type of the object a details field points to, "" for
// ordinary fields
func auditIDType(entry models.AuditLogEntry, field string) string {
	if field == "copied_from" {
		return entry.EntityType
	}
	return auditIDFields[field]
}

func auditURL(typ, id string) string {
	id = url.PathEscape(id)
	switch typ {
	case "template":
		return "/templates/" + id
	case "campaign":
		return "/campaigns/" + id
	case "recipient_list":
		return "/recipients/" + id
	case "block":
		return "/blocks/" + id
	case "domain":
		return "/domains/" + id
	case "job":
		return "/jobs/" + id
	case "user":
		return "/settings/users/" + id + "/edit"
	case "dkim_key":
		return "/dkim/" + id
	case "api_key":
		return "/settings/api-keys"
	}
	return ""
}

func asList(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return []any{v}
}

// auditViews prepares entries for the page: names of the objects, readable
// details and the full JSON.
func (h *Handlers) auditViews(entries []models.AuditLogEntry) []auditView {
	details := make([]map[string]any, len(entries))
	var refs []repository.AuditRef
	for i, e := range entries {
		details[i] = parseAuditDetails(e)
		refs = append(refs, repository.AuditRef{Type: e.EntityType, ID: e.EntityID})
		for k, v := range details[i] {
			if typ := auditIDType(e, k); typ != "" {
				for _, id := range asList(v) {
					refs = append(refs, repository.AuditRef{Type: typ, ID: fmt.Sprint(id)})
				}
			}
		}
	}
	names, err := h.settings.AuditNames(refs)
	if err != nil {
		// the log is still readable with bare IDs
		h.logger.Error("failed to resolve names of the audit log", "error", err)
	}

	views := make([]auditView, len(entries))
	for i, e := range entries {
		views[i] = buildAuditView(e, details[i], names)
	}
	return views
}

func buildAuditView(e models.AuditLogEntry, details map[string]any, names map[repository.AuditRef]repository.AuditName) auditView {
	v := auditView{AuditLogEntry: e, ShortID: e.EntityID}
	if id := []rune(e.EntityID); len(id) > 8 {
		v.ShortID = string(id[:8]) + "…"
	}
	if n, ok := names[repository.AuditRef{Type: e.EntityType, ID: e.EntityID}]; ok {
		v.Name = n.Name
		if n.Exists {
			v.URL = auditURL(e.EntityType, e.EntityID)
		}
	}
	if e.EntityType == "variable" {
		v.Name, v.URL = e.EntityID, "/settings/variables"
	}
	if e.EntityType == "server" && e.EntityID != "" {
		v.Name, v.URL = e.EntityID, "/servers/"+url.PathEscape(e.EntityID)
	}
	v.ViaMCP = details["source"] == "mcp"
	if v.ViaMCP {
		v.MCPToken, _ = details["token"].(string)
	}

	changes, hasChanges := details["changes"].(map[string]any)
	for _, f := range sortedKeys(changes) {
		c, _ := changes[f].(map[string]any)
		key, param, _ := strings.Cut(f, ".")
		v.Changes = append(v.Changes, auditChange{key, param, auditText(key, c["old"]), auditText(key, c["new"])})
	}
	// the status of a launch changed through MCP
	statusChange := e.EntityType == "job" && details["from"] != nil && details["to"] != nil
	if statusChange {
		v.Changes = append(v.Changes, auditChange{"status", "", auditText("status", details["from"]), auditText("status", details["to"])})
	}
	v.Raw = auditLines(auditRaw(e), statusChange)
	v.NoChange = hasChanges && len(changes) == 0 && details["content_changed"] != true && details["password_changed"] != true

	from, to := details["from_version"], details["version"]
	if from != nil && to != nil && e.EntityType == "template" && v.URL != "" {
		v.DiffURL = v.URL + "/diff?" + url.Values{"v1": {fmt.Sprint(from)}, "v2": {fmt.Sprint(to)}}.Encode()
	}

	for _, k := range sortedKeys(details) {
		val := details[k]
		switch {
		case auditHidden[k] || val == nil || val == "",
			v.ViaMCP && k == "source",
			// only worth a line when it happened
			(k == "password_changed" || k == "content_changed") && val == false,
			statusChange && (k == "from" || k == "to"),
			k == "fields" && len(v.Changes) > 0,
			// already shown as the name of the object
			(k == "name" || k == "email" || k == "list" || k == "domain" || k == "server" && e.EntityType == "server") && val == v.Name:
			continue
		}
		row := auditRow{Key: k}
		typ := auditIDType(e, k)
		for _, item := range asList(val) {
			if typ == "" {
				row.Values = append(row.Values, auditText(k, item))
				continue
			}
			id := fmt.Sprint(item)
			value := auditValue{Text: id}
			if n, ok := names[repository.AuditRef{Type: typ, ID: id}]; ok {
				// the campaign gives a launch its name, so it says nothing here
				if n.Name != "" && typ != "job" {
					value.Text = n.Name
				}
				if n.Exists {
					value.URL = auditURL(typ, id)
				}
			}
			row.Values = append(row.Values, value)
		}
		if len(row.Values) > 0 {
			v.Rows = append(v.Rows, row)
		}
	}
	return v
}

// auditText renders one value of the given field
func auditText(field string, v any) auditValue {
	switch x := v.(type) {
	case nil:
		return auditValue{Text: "empty", Key: "audit.v.empty"}
	case bool:
		if x {
			return auditValue{Text: "yes", Key: "audit.v.yes"}
		}
		return auditValue{Text: "no", Key: "audit.v.no"}
	case string:
		if x == "" {
			return auditValue{Text: "empty", Key: "audit.v.empty"}
		}
		switch x {
		case audit.Hidden:
			return auditValue{Text: x, Key: "audit.v.hidden"}
		case audit.NotRecorded:
			return auditValue{Text: x, Key: "audit.v.not_recorded"}
		}
		switch field {
		case "field", "fields":
			return auditValue{Text: x, Key: "audit.f." + x}
		case "section", "source", "role", "status", "outcome", "method", "unsubscribed_by":
			return auditValue{Text: x, Key: "audit.v." + field + "." + x}
		}
		if t, err := time.Parse(time.RFC3339, x); err == nil {
			return auditValue{Text: x, Time: t}
		}
		return auditValue{Text: x}
	case json.Number:
		return auditValue{Text: x.String()}
	}
	return auditValue{Text: auditEncode(v, "")}
}

// auditRaw is the whole entry as indented JSON. Details that are JSON are
// nested as they are, so nothing in the entry is hidden or cut.
func auditRaw(e models.AuditLogEntry) string {
	var details any
	if json.Valid([]byte(e.Details)) {
		details = json.RawMessage(e.Details)
	} else if e.Details != "" {
		details = e.Details
	}
	return auditEncode(struct {
		ID         int64     `json:"id"`
		CreatedAt  time.Time `json:"created_at"`
		UserID     string    `json:"user_id"`
		UserEmail  string    `json:"user_email"`
		Action     string    `json:"action"`
		EntityType string    `json:"entity_type"`
		EntityID   string    `json:"entity_id"`
		IPAddress  string    `json:"ip_address"`
		Details    any       `json:"details"`
	}{e.ID, e.CreatedAt, e.UserID, e.UserEmail, e.Action, e.EntityType, e.EntityID, e.IPAddress, details}, "  ")
}

// auditLines splits the output of auditRaw and marks the values before and
// after a change. A changed field, stored as details.changes.<field>.{old,new},
// becomes two lines with the name of the field, so that "old" and "new" do not
// look like its real keys; a missing value (null) gets no line. For a status
// change of a launch details.from/to are marked. An indent tells the depth
// reliably, as JSON has no raw line breaks inside strings.
func auditLines(raw string, statusChange bool) []auditLine {
	const oldKey, newKey = `        "old": `, `        "new": `
	var lines []auditLine
	inChanges := false
	src := strings.Split(raw, "\n")
	for i := 0; i < len(src); i++ {
		text := src[i]
		body := strings.TrimLeft(text, " ")
		indent := len(text) - len(body)
		mark := ""
		if indent <= 4 {
			key, _, _ := strings.Cut(body, ":")
			inChanges = indent == 4 && key == `"changes"`
			if indent == 4 && statusChange {
				mark = map[string]string{`"from"`: "old", `"to"`: "new"}[key]
			}
		}
		if inChanges && indent == 6 && i+3 < len(src) && strings.HasPrefix(src[i+1], oldKey) &&
			strings.HasPrefix(src[i+2], newKey) && strings.HasPrefix(src[i+3], "      }") {
			field := strings.TrimSuffix(text, "{")
			comma := strings.TrimPrefix(src[i+3], "      }")
			before := strings.TrimSuffix(strings.TrimPrefix(src[i+1], oldKey), ",")
			after := strings.TrimPrefix(src[i+2], newKey)
			if before != "null" {
				lines = append(lines, auditLine{field + before + comma, "old"})
			}
			if after != "null" {
				lines = append(lines, auditLine{field + after + comma, "new"})
			}
			i += 3
			continue
		}
		lines = append(lines, auditLine{text, mark})
	}
	return lines
}

func auditEncode(v any, indent string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // the template escapes it
	enc.SetIndent("", indent)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSpace(buf.String())
}

func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

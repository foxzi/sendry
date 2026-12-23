// Package audit builds the "what was changed" part of the audit log entries.
package audit

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/foxzi/sendry/internal/web/models"
)

// maxValueLen caps one stored value, so that a large HTML does not bloat the
// log. A longer value is cut and marked with the ellipsis.
const maxValueLen = 4000

// Hidden replaces a value that looks like a secret.
const Hidden = "[hidden: looks like a secret]"

// The same rules as list_global_variables of the MCP server (mcp/tools_admin.go):
// what it hides must not come out through the audit log.
var (
	secretKey   = regexp.MustCompile(`(?i)(secret|pass(word|wd)?|pwd|token|api[_-]?key|private|credential|bearer|cookie|signing|salt)`)
	secretValue = regexp.MustCompile(`^\s*(sk_|smcp_|ghp_|gho_|github_pat_|xox[bpas]-|AKIA|-----BEGIN )`)
)

// Variable is the value of a variable as the log may keep it.
func Variable(key, value string) string {
	if value != "" && (secretKey.MatchString(key) || secretValue.MatchString(value)) {
		return Hidden
	}
	return value
}

// AddVariable records a changed variable; of a secret one only the fact.
func (c Changes) AddVariable(field, key, old, new string) {
	if old != new {
		c[field] = Change{Old: capValue(Variable(key, old)), New: capValue(Variable(key, new))}
	}
}

// NotRecorded replaces a value the log must not keep.
const NotRecorded = "[not recorded]"

// WithoutVariableValues keeps which variables changed, but not their values:
// changes made through MCP are logged this way.
func (c Changes) WithoutVariableValues() Changes {
	for f, ch := range c {
		if f != "variables" && !strings.HasPrefix(f, "variables.") {
			continue
		}
		if ch.Old != nil {
			ch.Old = NotRecorded
		}
		if ch.New != nil {
			ch.New = NotRecorded
		}
		c[f] = ch
	}
	return c
}

// Change is one changed field: its value before and after.
type Change struct {
	Old any `json:"old"`
	New any `json:"new"`
}

// Changes maps a field to its change. A dot separates the key of a nested
// value: "variables.city". It goes to the details under the "changes" key.
type Changes map[string]Change

// Add records the field if its value differs. Values must be comparable
// (strings, numbers, booleans).
func (c Changes) Add(field string, old, new any) {
	if old == new {
		return
	}
	c[field] = Change{Old: capValue(old), New: capValue(new)}
}

// AddVariables compares two JSON objects key by key. Texts that are not JSON
// objects are compared as a whole.
func (c Changes) AddVariables(field, old, new string) {
	if old == new {
		return
	}
	before, ok1 := parseObject(old)
	after, ok2 := parseObject(new)
	if !ok1 || !ok2 {
		c.Add(field, old, new)
		return
	}
	for k, v := range before {
		if n, ok := after[k]; ok {
			c.AddVariable(field+"."+k, k, v, n)
		} else {
			c[field+"."+k] = Change{Old: capValue(Variable(k, v))}
		}
	}
	for k, n := range after {
		if _, ok := before[k]; !ok {
			c[field+"."+k] = Change{New: capValue(Variable(k, n))}
		}
	}
}

// parseObject reads a JSON object; values that are not strings are kept as
// their JSON text. An empty text is an empty object.
func parseObject(s string) (map[string]string, bool) {
	out := map[string]string{}
	if strings.TrimSpace(s) == "" {
		return out, true
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil, false
	}
	for k, v := range raw {
		if str, ok := v.(string); ok {
			out[k] = str
			continue
		}
		b, _ := json.Marshal(v)
		out[k] = string(b)
	}
	return out, true
}

func capValue(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	if r := []rune(s); len(r) > maxValueLen {
		return string(r[:maxValueLen]) + "…"
	}
	return s
}

// Campaign compares the settings of a campaign.
func Campaign(old, new *models.Campaign) Changes {
	c := Changes{}
	c.Add("name", old.Name, new.Name)
	c.Add("description", old.Description, new.Description)
	c.Add("from_email", old.FromEmail, new.FromEmail)
	c.Add("from_name", old.FromName, new.FromName)
	c.Add("reply_to", old.ReplyTo, new.ReplyTo)
	c.AddVariables("variables", old.Variables, new.Variables)
	c.Add("track_opens", old.TrackOpens, new.TrackOpens)
	c.Add("track_clicks", old.TrackClicks, new.TrackClicks)
	c.Add("add_utm", old.AddUTM, new.AddUTM)
	return c
}

// Variants compares the active template versions of a campaign (a version with
// no weight is switched off and only kept for the history).
func Variants(old, new []models.CampaignVariant) Changes {
	type variant struct{ template, templateID, subject string }
	index := func(list []models.CampaignVariant) map[string]variant {
		m := map[string]variant{}
		for _, v := range list {
			if v.Weight > 0 {
				m[v.Name] = variant{v.TemplateName, v.TemplateID, v.SubjectOverride}
			}
		}
		return m
	}
	before, after := index(old), index(new)
	names := map[string]bool{}
	for n := range before {
		names[n] = true
	}
	for n := range after {
		names[n] = true
	}
	c := Changes{}
	for n := range names {
		b, a := before[n], after[n]
		if b.templateID != a.templateID {
			c["variant."+n] = Change{Old: b.template, New: a.template}
		}
		c.Add("variant_subject."+n, b.subject, a.subject)
	}
	return c
}

// Template compares a template. The email body is not stored here, the
// template keeps its own versions: the caller adds their numbers.
func Template(old, new *models.Template) Changes {
	c := Changes{}
	c.Add("name", old.Name, new.Name)
	c.Add("description", old.Description, new.Description)
	c.Add("subject", old.Subject, new.Subject)
	c.Add("preheader", old.Preheader, new.Preheader)
	c.Add("folder", old.Folder, new.Folder)
	c.AddVariables("variables", old.Variables, new.Variables)
	return c
}

// Block compares an email block.
func Block(old, new *models.EmailBlock) Changes {
	c := Changes{}
	c.Add("name", old.Name, new.Name)
	c.Add("category", old.Category, new.Category)
	c.Add("html", old.HTML, new.HTML)
	c.Add("preview_text", old.PreviewText, new.PreviewText)
	c.Add("border_radius", old.BorderRadius, new.BorderRadius)
	c.Add("padding_v", old.PaddingV, new.PaddingV)
	c.Add("padding_h", old.PaddingH, new.PaddingH)
	c.Add("background", old.Background, new.Background)
	return c
}

// SMTPServer compares the settings of an SMTP server. The password is not
// among them, not even encrypted: the caller only tells that it was replaced.
func SMTPServer(old, new *models.UserSMTPServer) Changes {
	c := Changes{}
	c.Add("name", old.Name, new.Name)
	c.Add("host", old.Host, new.Host)
	c.Add("port", old.Port, new.Port)
	c.Add("username", old.Username, new.Username)
	c.Add("encryption", old.Encryption, new.Encryption)
	c.Add("from_address", old.FromAddress, new.FromAddress)
	c.Add("from_name", old.FromName, new.FromName)
	return c
}

// Domain compares the settings of a domain.
func Domain(old, new *models.Domain) Changes {
	c := Changes{}
	c.Add("mode", old.Mode, new.Mode)
	c.Add("default_from", old.DefaultFrom, new.DefaultFrom)
	c.Add("dkim_enabled", old.DKIMEnabled, new.DKIMEnabled)
	c.Add("dkim_selector", old.DKIMSelector, new.DKIMSelector)
	c.Add("dkim_key_id", old.DKIMKeyID, new.DKIMKeyID)
	c.Add("rate_limit_hour", old.RateLimitHour, new.RateLimitHour)
	c.Add("rate_limit_day", old.RateLimitDay, new.RateLimitDay)
	c.Add("rate_limit_recipients", old.RateLimitRecipients, new.RateLimitRecipients)
	c.addList("redirect_to", old.RedirectTo, new.RedirectTo)
	c.addList("bcc_to", old.BCCTo, new.BCCTo)
	return c
}

// APIKey compares the settings of an API key; the key itself never changes.
func APIKey(old, new *models.APIKey) Changes {
	c := Changes{}
	c.Add("name", old.Name, new.Name)
	c.addList("permissions", jsonList(old.Permissions), jsonList(new.Permissions))
	c.addList("allowed_domains", old.AllowedDomains, new.AllowedDomains)
	c.Add("rate_limit_minute", old.RateLimitMinute, new.RateLimitMinute)
	c.Add("rate_limit_hour", old.RateLimitHour, new.RateLimitHour)
	c.Add("active", old.Active, new.Active)
	return c
}

// RecipientList compares the settings of a recipient list.
func RecipientList(old, new *models.RecipientList) Changes {
	c := Changes{}
	c.Add("name", old.Name, new.Name)
	c.Add("description", old.Description, new.Description)
	return c
}

// addList records a changed list as one text; the order does not matter.
func (c Changes) addList(field string, old, new []string) {
	join := func(list []string) string {
		list = slices.Clone(list)
		slices.Sort(list)
		return strings.Join(list, ", ")
	}
	c.Add(field, join(old), join(new))
}

func jsonList(s string) []string {
	var list []string
	_ = json.Unmarshal([]byte(s), &list)
	return list
}

// Package drift compares what the panel deployed for a domain with what an MTA
// server reports. The domain pages and the MCP tools share it.
package drift

import (
	"slices"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// Deployment states shown for a domain on a server.
const (
	Synced      = "synced"       // the server has what the panel deployed
	Outdated    = "outdated"     // the panel's settings changed after the deployment
	Failed      = "failed"       // the last deployment failed
	Missing     = "missing"      // the panel deployed it, the server does not have it
	Differs     = "differs"      // the server has it with other settings
	Unknown     = "unknown"      // the server could not be asked
	NotDeployed = "not_deployed" // the panel never deployed it there
)

// settings is the part of a domain's config that the panel deploys,
// in one shape for both sides of the comparison.
type settings struct {
	Mode           string
	DefaultFrom    string
	RedirectTo     []string
	BCCTo          []string
	DKIM           bool
	DKIMSelector   string
	RateHour       int
	RateDay        int
	RateRecipients int
}

// panelSettings mirrors domainops.Deployer: DKIM is sent only when a
// linked key exists, with that key's selector.
func panelSettings(d *models.Domain, key func() *models.DKIMKey) settings {
	s := settings{
		Mode:           ModeOrDefault(d.Mode),
		DefaultFrom:    d.DefaultFrom,
		RedirectTo:     d.RedirectTo,
		BCCTo:          d.BCCTo,
		RateHour:       d.RateLimitHour,
		RateDay:        d.RateLimitDay,
		RateRecipients: d.RateLimitRecipients,
	}
	if d.DKIMEnabled && d.DKIMKeyID != "" {
		if k := key(); k != nil {
			s.DKIM = true
			s.DKIMSelector = k.Selector
		}
	}
	return s
}

func serverSettings(d *sendry.Domain) settings {
	s := settings{
		Mode:        ModeOrDefault(d.Mode),
		DefaultFrom: d.DefaultFrom,
		RedirectTo:  d.RedirectTo,
		BCCTo:       d.BCCTo,
	}
	if d.DKIM != nil && d.DKIM.Enabled {
		s.DKIM = true
		s.DKIMSelector = d.DKIM.Selector
	}
	if d.RateLimit != nil {
		s.RateHour = d.RateLimit.MessagesPerHour
		s.RateDay = d.RateLimit.MessagesPerDay
		s.RateRecipients = d.RateLimit.RecipientsPerMessage
	}
	return s
}

// ModeOrDefault is the mode of a domain; an empty one means production.
func ModeOrDefault(mode string) string {
	if mode == "" {
		return "production"
	}
	return mode
}

// diff lists the settings that differ, as i18n key suffixes
// (infra.diff.<name>).
func diff(want, got settings) []string {
	var out []string
	if want.Mode != got.Mode {
		out = append(out, "mode")
	}
	if want.DKIM != got.DKIM || want.DKIMSelector != got.DKIMSelector {
		out = append(out, "dkim")
	}
	if want.RateHour != got.RateHour || want.RateDay != got.RateDay || want.RateRecipients != got.RateRecipients {
		out = append(out, "rate_limit")
	}
	if want.DefaultFrom != got.DefaultFrom {
		out = append(out, "default_from")
	}
	if !slices.Equal(want.RedirectTo, got.RedirectTo) {
		out = append(out, "redirect_to")
	}
	if !slices.Equal(want.BCCTo, got.BCCTo) {
		out = append(out, "bcc_to")
	}
	return out
}

// Diff lists the settings a deployment of the panel's domain would change on
// a server that has it. key is as in Compare.
func Diff(d *models.Domain, key func() *models.DKIMKey, onServer *sendry.Domain) []string {
	return diff(panelSettings(d, key), serverSettings(onServer))
}

// State is a domain's state on one server.
type State struct {
	Status    string
	Diff      []string
	CheckedAt time.Time
	Error     string
}

// NeedsSync reports whether a redeploy would fix the state.
func (s State) NeedsSync() bool {
	return s.Status == Outdated || s.Status == Missing || s.Status == Differs
}

// Answer is what a server said about the domain.
type Answer struct {
	Asked  bool
	Domain *sendry.Domain // nil: the server does not have it
	Err    error
}

// Compare computes the state of a domain on one server it was deployed to.
// key gives the DKIM key linked to the domain, nil when there is none.
func Compare(d *models.Domain, dep models.DomainDeployment, key func() *models.DKIMKey, a Answer) State {
	var st State
	switch {
	case dep.Status == "failed":
		st.Status = Failed
		st.Error = dep.Error
	case dep.Status == "outdated" || dep.ConfigHash != d.ConfigHash():
		st.Status = Outdated
	case !a.Asked || a.Err != nil:
		st.Status = Unknown
		if a.Err != nil {
			st.Error = a.Err.Error()
		}
	case a.Domain == nil:
		st.Status = Missing
	default:
		st.Status = Synced
		if st.Diff = diff(panelSettings(d, key), serverSettings(a.Domain)); len(st.Diff) > 0 {
			st.Status = Differs
		}
	}
	return st
}

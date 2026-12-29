package models

import (
	"slices"
	"strings"
	"time"
)

// DeliveryRule is for mail from a sender domain to some recipient domains. It
// is of one of two kinds: a rule without RetryOn names the servers such mail
// goes through, a rule with it sends such mail again after an error.
type DeliveryRule struct {
	ID         string   `json:"id"`
	FromDomain string   `json:"from_domain"` // sender domain; empty: any
	Domains    []string `json:"domains"`     // recipient domains, lowercase; none: any
	// Servers are the names of the servers to send through, or to send again
	// through; only for a retry there can be none: any other server of the
	// sender domain.
	Servers []string `json:"servers"`
	// RetryOn are the error types (stats.ErrorType) after which the email is
	// sent again.
	RetryOn   []string  `json:"retry_on"`
	UpdatedAt time.Time `json:"updated_at"`
}

// IsRetry reports whether the rule sends mail again after an error.
func (rule DeliveryRule) IsRetry() bool { return len(rule.RetryOn) > 0 }

// Overlaps reports whether both rules are of the same kind, for the same
// sender and share a recipient domain (or are both for any recipient).
func (rule *DeliveryRule) Overlaps(other *DeliveryRule) (domain string, ok bool) {
	if rule.IsRetry() != other.IsRetry() || rule.FromDomain != other.FromDomain {
		return "", false
	}
	if len(rule.Domains) == 0 && len(other.Domains) == 0 {
		return "", true
	}
	for _, d := range rule.Domains {
		if slices.Contains(other.Domains, d) {
			return d, true
		}
	}
	return "", false
}

// exactness orders the rules matching an email: a rule of the sender domain
// goes before a rule of any sender, then one naming the recipient domain
// before one of any recipient. A rule that does not match is -1.
func (rule *DeliveryRule) exactness(from, to string) int {
	n := 0
	if rule.FromDomain != "" {
		if rule.FromDomain != from {
			return -1
		}
		n += 2
	}
	if len(rule.Domains) > 0 {
		if !slices.Contains(rule.Domains, to) {
			return -1
		}
		n++
	}
	return n
}

// DeliveryRules are all rules; no two of them overlap.
type DeliveryRules []DeliveryRule

// Prefer narrows the servers to those preferred for mail from the sender to
// the recipients, keeping the order. A rule none of whose servers is among the
// given ones is passed over: a rule is a preference and never leaves mail
// without a server.
func (rules DeliveryRules) Prefer(servers []string, from string, recipients ...string) []string {
	for _, email := range recipients {
		rule := rules.find(from, email, false)
		if rule == nil {
			continue
		}
		var preferred []string
		for _, s := range servers {
			if slices.Contains(rule.Servers, s) {
				preferred = append(preferred, s)
			}
		}
		if len(preferred) > 0 {
			servers = preferred
		}
	}
	return servers
}

// Retry returns the rule that says when to send mail from the sender to the
// recipient again through another server, or nil.
func (rules DeliveryRules) Retry(from, recipient string) *DeliveryRule {
	return rules.find(from, recipient, true)
}

// find returns the most exact rule of the kind for the email.
func (rules DeliveryRules) find(from, recipient string, retry bool) *DeliveryRule {
	fromDomain, toDomain := addressDomain(from), addressDomain(recipient)
	var best *DeliveryRule
	bestExactness := -1
	for i := range rules {
		if rules[i].IsRetry() != retry {
			continue
		}
		if n := rules[i].exactness(fromDomain, toDomain); n > bestExactness {
			best, bestExactness = &rules[i], n
		}
	}
	return best
}

// addressDomain returns the domain of "a@b.c" or "Name <a@b.c>", lowercase.
func addressDomain(email string) string {
	at := strings.LastIndex(email, "@")
	if at < 0 {
		return ""
	}
	return strings.ToLower(strings.TrimRight(email[at+1:], "> "))
}

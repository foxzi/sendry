package dnssync

import (
	"fmt"
	"strings"
)

// Forms of the recommended SPF record.
const (
	SPFFormInclude = "include" // refers to the domain in the global variable spf_include
	SPFFormPlain   = "plain"   // spf_include is not set: only "a mx"
	SPFFormIPs     = "ips"     // lists the addresses of the MTA servers
)

// Variant is one of several equally good values of a recommended record.
type Variant struct {
	Key      string
	Expected string
	Replaces []string // terms of another variant that this one makes unnecessary
}

// VariantResult is what publishing a variant would do with the current record.
type VariantResult struct {
	Key      string
	Proposed string
	Action   Action
	Note     string
	Selected bool // the variant the plan is built with
}

// Hint is the English text of the variant's note.
func (v VariantResult) Hint() string { return noteHints[v.Note] }

func spfWith(terms ...string) string {
	return strings.Join(append(append([]string{"v=spf1", "a", "mx"}, terms...), "~all"), " ")
}

// WithSPFServers adds the form that lists the servers' addresses to the SPF
// entry. complete tells that the addresses of all servers are known: only
// then the form replaces the include, otherwise it could leave a server out.
// Without addresses the entries are returned as they are.
func WithSPFServers(entries []PlanEntry, spfInclude string, ips []string, complete bool) []PlanEntry {
	if len(ips) == 0 {
		return entries
	}
	terms := make([]string, len(ips))
	for i, ip := range ips {
		if strings.Contains(ip, ":") {
			terms[i] = "ip6:" + ip
		} else {
			terms[i] = "ip4:" + ip
		}
	}
	byIP := Variant{Key: SPFFormIPs, Expected: spfWith(terms...)}
	primary := SPFFormPlain
	if s := strings.TrimSpace(spfInclude); s != "" {
		primary = SPFFormInclude
		if complete {
			byIP.Replaces = []string{"include:" + s}
		}
	}

	out := append([]PlanEntry(nil), entries...)
	for i := range out {
		if out[i].Kind == RecordSPF {
			out[i].Variants = []Variant{{Key: primary, Expected: out[i].Expected}, byIP}
		}
	}
	return out
}

// Evaluate decides what publishing the entry would do. An entry with
// variants uses the one the current record already satisfies, else the first.
func (e PlanEntry) Evaluate(current string) (Decision, []VariantResult) {
	if len(e.Variants) == 0 {
		return Evaluate(e.Kind, e.Expected, current), nil
	}
	decisions := make([]Decision, len(e.Variants))
	results := make([]VariantResult, len(e.Variants))
	selected := -1
	for i, v := range e.Variants {
		d := evaluateVariant(e.Kind, v, current)
		decisions[i] = d
		results[i] = VariantResult{Key: v.Key, Proposed: d.Proposed, Action: d.Action, Note: d.Note}
		if selected < 0 && d.Action == ActionNoop {
			selected = i
		}
	}
	selected = max(selected, 0)
	results[selected].Selected = true
	return decisions[selected], results
}

func evaluateVariant(kind RecordType, v Variant, current string) Decision {
	kept := dropSPFTerms(current, v.Replaces)
	d := Evaluate(kind, v.Expected, kept)
	if kept != current {
		d.Action, d.Note = ActionUpdate, NoteSPFSwap
		d.Reason = fmt.Sprintf("replaces %s", strings.Join(v.Replaces, " "))
	}
	return d
}

// dropSPFTerms returns the record without the given terms; a record that
// has none of them is returned unchanged.
func dropSPFTerms(record string, drop []string) string {
	if len(drop) == 0 {
		return record
	}
	gone := make(map[string]bool, len(drop))
	for _, t := range drop {
		gone[spfTermKey(t)] = true
	}
	terms := strings.Fields(NormalizeTXT(record))
	kept := make([]string, 0, len(terms))
	for _, t := range terms {
		if !gone[spfTermKey(t)] {
			kept = append(kept, t)
		}
	}
	if len(kept) == len(terms) {
		return record
	}
	return strings.Join(kept, " ")
}

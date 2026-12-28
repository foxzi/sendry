package dnssync

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/foxzi/sendry/internal/dnscheck"
)

// TXTLookup matches net.Resolver.LookupTXT; tests replace it.
type TXTLookup func(ctx context.Context, name string) ([]string, error)

// NoteDiffers is the Note of a record that is not the recommended one.
const NoteDiffers = "differs"

// CompareWithRecommended marks SPF, DKIM and DMARC results that exist but
// differ from the recommended values, and recounts the summary. It is shared
// by the panel's domain page and the MCP tool so both report the same.
func CompareWithRecommended(ctx context.Context, res *dnscheck.DomainCheckResult, recommended []PlanEntry, lookupTXT TXTLookup) {
	for _, e := range recommended {
		if e.Action == ActionSkip || e.Name == "" {
			continue
		}
		i := findResult(res.Results, string(e.Kind))
		if i < 0 || res.Results[i].Status != "ok" {
			// Missing or malformed records already carry a clearer message.
			continue
		}
		records, err := lookupTXT(ctx, e.Name)
		if err != nil {
			var dnsErr *net.DNSError
			if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
				continue // transient failure: keep the plain check result
			}
		}
		r := &res.Results[i]
		// Same rules as publishing: an SPF record that has every recommended
		// term (of either form) and a DKIM record with the same key are fine as they are.
		if d, _ := e.Evaluate(PickTXT(records, e.Expected)); d.Action == ActionNoop {
			r.Message = "Matches the recommended value"
		} else {
			r.Status = "warning"
			r.Message, r.Note = "Differs from the recommended value", NoteDiffers
		}
	}

	res.Summary = dnscheck.Summary{}
	for _, r := range res.Results {
		switch r.Status {
		case "ok":
			res.Summary.OK++
		case "warning":
			res.Summary.Warnings++
		case "error":
			res.Summary.Errors++
		case "not_found":
			res.Summary.NotFound++
		}
	}
}

// findResult returns the index of the check result of the given kind
// (SPF, DKIM, DMARC); dnscheck names them "SPF Record", "DKIM Record (...)".
func findResult(results []dnscheck.CheckResult, kind string) int {
	for i, r := range results {
		if strings.HasPrefix(r.Type, kind+" ") {
			return i
		}
	}
	return -1
}

// PickTXT returns the record matching expected, else the first one of the
// same family (v=spf1, v=DMARC1, v=DKIM1), else "".
func PickTXT(records []string, expected string) string {
	want := NormalizeTXT(expected)
	for _, r := range records {
		if NormalizeTXT(r) == want {
			return r
		}
	}
	family := txtFamily(want)
	for _, r := range records {
		if family != "" && txtFamily(NormalizeTXT(r)) == family {
			return r
		}
	}
	return ""
}

func txtFamily(s string) string {
	tag, _, _ := strings.Cut(s, ";")
	tag, _, _ = strings.Cut(tag, " ")
	if !strings.HasPrefix(tag, "v=") {
		return ""
	}
	return strings.ToLower(tag)
}

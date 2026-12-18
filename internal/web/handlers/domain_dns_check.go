package handlers

import (
	"context"

	"github.com/foxzi/sendry/internal/dnscheck"
	"github.com/foxzi/sendry/internal/web/dnssync"
)

// checkDomainRecords checks the domain's mail records from the panel itself
// and marks SPF, DKIM and DMARC records that exist but differ from the
// values the panel recommends (the ones dns-sync would publish).
func checkDomainRecords(ctx context.Context, domain, selector string, recommended []dnssync.PlanEntry, lookupTXT dnssync.TXTLookup) (*dnscheck.DomainCheckResult, error) {
	res, err := dnscheck.CheckDomain(ctx, domain, dnscheck.CheckOptions{Selector: selector})
	if err != nil {
		return nil, err
	}
	dnssync.CompareWithRecommended(ctx, res, recommended, lookupTXT)
	return res, nil
}

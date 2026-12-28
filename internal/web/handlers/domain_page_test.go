package handlers

import (
	"context"
	"testing"

	"github.com/foxzi/sendry/internal/dnscheck"
	"github.com/foxzi/sendry/internal/web/drift"
)

func TestOverallState(t *testing.T) {
	st := func(statuses ...string) map[string]deploymentState {
		m := map[string]deploymentState{}
		for i, s := range statuses {
			m[string(rune('a'+i))] = deploymentState{Status: s}
		}
		return m
	}
	for _, tt := range []struct {
		states map[string]deploymentState
		want   string
	}{
		{nil, "none"},
		{st(drift.Synced, drift.Synced), "synced"},
		{st(drift.Synced, drift.Unknown), "unknown"},
		{st(drift.Unknown, drift.Outdated), "sync"},
		{st(drift.Missing), "sync"},
		{st(drift.Differs, drift.Failed), "failed"},
	} {
		if got := overallState(tt.states); got != tt.want {
			t.Errorf("overallState(%v) = %q, want %q", tt.states, got, tt.want)
		}
		if overallIcons[tt.want] == "" {
			t.Errorf("no icon for %q", tt.want)
		}
	}
}

// The page looks the results up by these names; the check names its results
// itself, so take them from a real run (the lookups may fail, the names stay).
func TestDNSResultsByRecord(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res, err := dnscheck.CheckDomain(ctx, "shop.example", dnscheck.CheckOptions{Selector: "mail"})
	if err != nil {
		t.Fatal(err)
	}
	got := dnsResultsByRecord(res.Results)
	for _, record := range []string{"SPF", "DKIM", "DMARC", "MX", "MTA-STS"} {
		if got[record] == nil {
			t.Errorf("no result for %s in %v", record, got)
		}
	}
}

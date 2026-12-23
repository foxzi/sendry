package dnssync

import "testing"

func spfEntry(complete bool) PlanEntry {
	base := []PlanEntry{{Kind: RecordSPF, Name: "example.com", Expected: "v=spf1 a mx include:_spf.example.net ~all"}}
	return WithSPFServers(base, "_spf.example.net", []string{"203.0.113.1", "2001:db8::1"}, complete)[0]
}

func TestSPFVariants(t *testing.T) {
	const ips = "ip4:203.0.113.1 ip6:2001:db8::1"
	for _, tc := range []struct {
		name, current string
		complete      bool
		selected      string
		include, byIP string
		action        Action
	}{
		{"no record", "", true, SPFFormInclude,
			"v=spf1 a mx include:_spf.example.net ~all", "v=spf1 a mx " + ips + " ~all", ActionCreate},
		{"include there", "v=spf1 a mx include:_SPF.example.net include:other.example -all", true, SPFFormInclude,
			"v=spf1 a mx include:_SPF.example.net include:other.example -all", "v=spf1 a mx include:other.example " + ips + " -all", ActionNoop},
		{"some addresses unknown, include stays", "v=spf1 a mx include:_spf.example.net -all", false, SPFFormInclude,
			"v=spf1 a mx include:_spf.example.net -all", "v=spf1 a mx include:_spf.example.net " + ips + " -all", ActionNoop},
		{"addresses there", "v=spf1 a mx " + ips + " -all", true, SPFFormIPs,
			"v=spf1 a mx " + ips + " include:_spf.example.net -all", "v=spf1 a mx " + ips + " -all", ActionNoop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, variants := spfEntry(tc.complete).Evaluate(tc.current)
			if d.Action != tc.action {
				t.Errorf("action = %s, want %s", d.Action, tc.action)
			}
			if variants[0].Proposed != tc.include || variants[1].Proposed != tc.byIP {
				t.Errorf("proposed = %q / %q", variants[0].Proposed, variants[1].Proposed)
			}
			for _, v := range variants {
				if v.Selected != (v.Key == tc.selected) {
					t.Errorf("%s selected = %v, want %s", v.Key, v.Selected, tc.selected)
				}
			}
		})
	}
}

func TestValidateValue(t *testing.T) {
	good := map[RecordType][]string{
		RecordSPF: {"v=spf1 -all", "v=spf1 a mx/24 a:mail.example.com ip4:1.2.3.4 ip4:1.2.3.0/24 ip6:2001:db8::/32 ?include:x.example ~all",
			"v=spf1 exists:%{i}.x.example redirect=_spf.example.com"},
		RecordDMARC: {"v=DMARC1; p=none", "v=DMARC1; p=reject; rua=mailto:a@example.com;"},
		RecordDKIM:  {"v=DKIM1; k=rsa; p=ABC", "p=ABC"},
	}
	bad := map[RecordType][]string{
		RecordSPF: {"", "a mx ~all", "v=spf1 ip4:1.2.3 ~all", "v=spf1 ip4:2001:db8::1 ~all", "v=spf1 include: ~all",
			"v=spf1 inclde:x.example ~all", "v=spf1 ip4:1.2.3.4, ~all", `v=spf1 a" "mx ~all`, "v=spf1 а mx ~all"},
		RecordDMARC: {"p=none", "v=DMARC1", "v=DMARC1; p=nope", "v=DMARC1; p=none; rua"},
		RecordDKIM:  {"v=DKIM1; k=rsa; p=", "hello"},
	}
	for kind, values := range good {
		for _, v := range values {
			if err := ValidateValue(kind, v); err != nil {
				t.Errorf("%s %q: %v", kind, v, err)
			}
		}
	}
	for kind, values := range bad {
		for _, v := range values {
			if ValidateValue(kind, v) == nil {
				t.Errorf("%s %q accepted", kind, v)
			}
		}
	}
}

package dnscheck

import (
	"net"
	"reflect"
	"strings"
	"testing"
)

func TestInterpretDNSBLAnswer(t *testing.T) {
	tests := []struct {
		name    string
		answer  []string
		codes   []string
		refusal string // part of the reason, empty for none
	}{
		{"no answer", nil, nil, ""},
		{"listed", []string{"127.0.0.2"}, []string{"127.0.0.2"}, ""},
		{"listed with several codes", []string{"127.0.0.4", "127.0.0.11"}, []string{"127.0.0.4", "127.0.0.11"}, ""},
		{"wrong zone", []string{"127.255.255.252"}, nil, "zone name"},
		{"public resolver", []string{"127.255.255.254"}, nil, "public DNS resolver"},
		{"too many queries", []string{"127.255.255.255"}, nil, "too many queries"},
		{"other refusal", []string{"127.255.255.1"}, nil, "refused the query"},
		{"outside 127.0.0.0/8", []string{"203.0.113.7"}, nil, "unexpected answer 203.0.113.7"},
		{"a listing wins over a refusal", []string{"127.255.255.254", "127.0.0.2"}, []string{"127.0.0.2"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var ips []net.IP
			for _, a := range tt.answer {
				ips = append(ips, net.ParseIP(a))
			}
			codes, refusal := InterpretDNSBLAnswer(ips)
			if !reflect.DeepEqual(codes, tt.codes) {
				t.Errorf("codes = %v, want %v", codes, tt.codes)
			}
			if (tt.refusal == "") != (refusal == "") || !strings.Contains(refusal, tt.refusal) {
				t.Errorf("refusal = %q, want it to contain %q", refusal, tt.refusal)
			}
		})
	}
}

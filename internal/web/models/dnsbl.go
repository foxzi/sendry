package models

import "time"

// DNSBLCheck is the last DNSBL check of a server's outgoing address.
// Result is the MTA's JSON answer, empty when the check failed with Error.
type DNSBLCheck struct {
	ServerName string
	IP         string
	Result     string
	Error      string
	CheckedAt  time.Time
}

package dnssync

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

// maxTXTLen keeps an edited value well under what fits in a DNS answer.
const maxTXTLen = 4096

// ValidateValue checks a record value typed by a person before it is
// published: a typo here makes receivers reject or ignore the whole record.
func ValidateValue(kind RecordType, value string) error {
	value = NormalizeTXT(value)
	if value == "" {
		return errors.New("the value is empty")
	}
	if len(value) > maxTXTLen {
		return fmt.Errorf("the value is longer than %d characters", maxTXTLen)
	}
	for _, c := range value {
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return fmt.Errorf("character %q is not allowed", c)
		}
	}
	switch kind {
	case RecordSPF:
		return validateSPF(value)
	case RecordDMARC:
		return validateDMARC(value)
	case RecordDKIM:
		if DKIMPublicKey(value) == "" {
			return errors.New("there is no public key (p=)")
		}
	}
	return nil
}

func validateSPF(value string) error {
	terms := strings.Fields(value)
	if !strings.EqualFold(terms[0], "v=spf1") {
		return errors.New("the record must start with v=spf1")
	}
	for _, t := range terms[1:] {
		if !validSPFTerm(t) {
			return fmt.Errorf("bad term %q", t)
		}
	}
	return nil
}

func validSPFTerm(term string) bool {
	t := strings.ToLower(term)
	// A modifier is name=value; mechanisms have ":" or "/" after the name.
	if i := strings.IndexAny(t, ":/="); i > 0 && t[i] == '=' {
		return i+1 < len(t)
	}
	t = strings.TrimLeft(t[:1], "+-~?") + t[1:]
	name, arg := t, ""
	if i := strings.IndexAny(t, ":/"); i >= 0 {
		name, arg = t[:i], t[i:]
	}
	switch name {
	case "all":
		return arg == ""
	case "include", "exists":
		return len(arg) > 1 && arg[0] == ':'
	case "a", "mx", "ptr":
		return arg == "" || len(arg) > 1
	case "ip4", "ip6":
		if len(arg) < 2 || arg[0] != ':' {
			return false
		}
		addr, err := netip.ParseAddr(arg[1:])
		if err != nil {
			prefix, err := netip.ParsePrefix(arg[1:])
			if err != nil {
				return false
			}
			addr = prefix.Addr()
		}
		return addr.Zone() == "" && addr.Is4() == (name == "ip4")
	}
	return false
}

func validateDMARC(value string) error {
	policy := ""
	for i, tag := range strings.Split(value, ";") {
		tag = strings.TrimSpace(tag)
		if tag == "" {
			continue
		}
		k, v, ok := strings.Cut(tag, "=")
		k, v = strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v)
		if i == 0 && (k != "v" || v != "DMARC1") {
			return errors.New("the record must start with v=DMARC1")
		}
		if !ok || k == "" || v == "" {
			return fmt.Errorf("bad tag %q", tag)
		}
		if k == "p" {
			policy = strings.ToLower(v)
		}
	}
	switch policy {
	case "none", "quarantine", "reject":
		return nil
	}
	return errors.New("the policy p= must be none, quarantine or reject")
}

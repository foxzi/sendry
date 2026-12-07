package handlers

import "testing"

func TestSenderDomain(t *testing.T) {
	for in, want := range map[string]string{
		"shop@Example.com":        "example.com",
		"Shop <shop@example.com>": "example.com",
		`"Shop, Inc" <a@mail.ru>`: "mail.ru",
		"broken":                  "",
	} {
		if got := senderDomain(in); got != want {
			t.Errorf("senderDomain(%q) = %q, want %q", in, got, want)
		}
	}
}

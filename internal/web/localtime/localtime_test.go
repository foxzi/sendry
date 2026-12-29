package localtime

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFromRequest(t *testing.T) {
	for value, want := range map[string]string{
		"Europe%2FMoscow":  "Europe/Moscow",
		"Europe/Moscow":    "Europe/Moscow",
		"UTC":              "UTC",
		"":                 "",
		"Local":            "",
		"Mars/Base":        "",
		"..%2Fetc%2Fhosts": "",
		"%zz":              "",
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.AddCookie(&http.Cookie{Name: CookieName, Value: value})
		got := ""
		if loc := FromRequest(r); loc != nil {
			got = loc.String()
		}
		if got != want {
			t.Errorf("cookie %q: zone %q, want %q", value, got, want)
		}
	}
	if FromRequest(httptest.NewRequest(http.MethodGet, "/", nil)) != nil {
		t.Error("zone without a cookie")
	}
}

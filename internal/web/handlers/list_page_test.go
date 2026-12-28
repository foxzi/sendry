package handlers

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

func TestDomainAndDKIMPages(t *testing.T) {
	h, _ := newDKIMTestHandlers(t)
	for i := range 30 {
		name := fmt.Sprintf("d%02d.example", i)
		createTestDKIMKey(t, h, name)
		createDKIMTestDomain(t, h, &models.Domain{Domain: name})
	}
	for path, handler := range map[string]http.HandlerFunc{
		"/domains":            h.CentralDomainsList,
		"/dkim":               h.CentralDKIMList,
		"/servers/mta-1/dkim": h.DKIMList,
	} {
		seen := map[string]bool{}
		// newest first; a page past the end is the last one
		for query, want := range map[string]struct {
			rows int
			link string
		}{
			"":         {25, path + "?page=2#results"},
			"?page=2":  {5, path + "?page=1#results"},
			"?page=99": {5, path + "?page=1#results"},
		} {
			req := httptest.NewRequest(http.MethodGet, path+query, nil)
			req.SetPathValue("server", "mta-1")
			rec := httptest.NewRecorder()
			handler(rec, req)
			body := rec.Body.String()
			rows := 0
			for i := range 30 {
				if name := fmt.Sprintf("d%02d.example", i); strings.Contains(body, ">"+name+"<") {
					rows++
					seen[name] = true
				}
			}
			if rows != want.rows || !strings.Contains(body, `href="`+want.link) {
				t.Errorf("%s%s: %d rows, want %d and a link to %s", path, query, rows, want.rows, want.link)
			}
		}
		if len(seen) != 30 {
			t.Errorf("%s: %d of 30 names on the pages", path, len(seen))
		}
	}
}

func TestListPageLinksKeepFilters(t *testing.T) {
	data := map[string]any{}
	req := httptest.NewRequest(http.MethodGet, "/settings/mcp-tokens?search=a%26b&revoked=1&page=2", nil)
	if n := len(listPage(req, data, make([]int, 60))); n != 25 {
		t.Errorf("%d rows, want 25", n)
	}
	for key, want := range map[string]string{
		"PrevURL": "/settings/mcp-tokens?page=1&revoked=1&search=a%26b#results",
		"NextURL": "/settings/mcp-tokens?page=3&revoked=1&search=a%26b#results",
	} {
		if data[key] != want {
			t.Errorf("%s = %v, want %s", key, data[key], want)
		}
	}
}

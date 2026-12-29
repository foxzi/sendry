package models

import (
	"slices"
	"testing"
)

func TestDeliveryRulesPrefer(t *testing.T) {
	rules := DeliveryRules{
		{Domains: []string{"icloud.com", "me.com"}, Servers: []string{"mx2"}},
		{Domains: []string{"mail.ru"}, Servers: []string{"mx1", "mx2"}},
		{Domains: []string{"gone.example"}, Servers: []string{"mx9"}},
	}
	all := []string{"mx1", "mx2", "mx3"}
	for _, tt := range []struct {
		name string
		to   []string
		want []string
	}{
		{"rule", []string{"a@icloud.com"}, []string{"mx2"}},
		{"case and display name", []string{"Ann <A@ICLOUD.com>"}, []string{"mx2"}},
		{"several servers", []string{"a@mail.ru"}, []string{"mx1", "mx2"}},
		{"no rule", []string{"a@gmail.com"}, all},
		{"subdomain is another domain", []string{"a@x.icloud.com"}, all},
		{"no server of the rule", []string{"a@gone.example"}, all},
		{"several recipients", []string{"a@gmail.com", "a@mail.ru", "a@me.com"}, []string{"mx2"}},
		{"not an address", []string{"icloud.com"}, all},
	} {
		if got := rules.Prefer(all, "x@shop.example", tt.to...); !slices.Equal(got, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestDeliveryRulesSender(t *testing.T) {
	rules := DeliveryRules{
		{ID: "any", Servers: []string{"mx1"}},
		{ID: "all", RetryOn: []string{"technical"}},
		{ID: "apple", Domains: []string{"icloud.com"}, Servers: []string{"mx2"}},
		{ID: "shop", FromDomain: "shop.example", RetryOn: []string{"spam"}},
		{ID: "shop-mail", FromDomain: "shop.example", Domains: []string{"mail.ru"}, Servers: []string{"mx3"}},
	}
	all := []string{"mx1", "mx2", "mx3"}
	for _, tt := range []struct{ from, to, server, retry string }{
		{"a@other.example", "a@gmail.com", "mx1", "all"},
		{"a@other.example", "a@icloud.com", "mx2", "all"},
		{"Shop <a@Shop.example>", "a@mail.ru", "mx3", "shop"},
		{"a@shop.example", "a@icloud.com", "mx2", "shop"},
		{"a@shop.example", "a@gmail.com", "mx1", "shop"},
	} {
		if got := rules.Prefer(all, tt.from, tt.to); !slices.Equal(got, []string{tt.server}) {
			t.Errorf("%s to %s: servers %v, want %s", tt.from, tt.to, got, tt.server)
		}
		if got := rules.Retry(tt.from, tt.to); got == nil || got.ID != tt.retry {
			t.Errorf("%s to %s: retry %+v, want %s", tt.from, tt.to, got, tt.retry)
		}
	}
	if got := rules[2:3].Retry("a@shop.example", "a@icloud.com"); got != nil {
		t.Errorf("a rule without errors to retry on: %+v", got)
	}
}

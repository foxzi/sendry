package audit

import (
	"reflect"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
)

func TestCampaign(t *testing.T) {
	old := &models.Campaign{Name: "Sale", FromName: "Shop", Variables: `{"city":"Moscow","gone":"x","same":"1"}`}
	new := &models.Campaign{Name: "Sale", FromName: "Shop 2", TrackOpens: true, Variables: `{"city":"Kazan","added":5,"same":"1"}`}
	want := Changes{
		"from_name":       {"Shop", "Shop 2"},
		"track_opens":     {false, true},
		"variables.city":  {"Moscow", "Kazan"},
		"variables.gone":  {"x", nil},
		"variables.added": {nil, "5"},
	}
	if got := Campaign(old, new); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := Campaign(old, old); len(got) != 0 {
		t.Errorf("no edit gave %v", got)
	}
}

func TestVariants(t *testing.T) {
	old := []models.CampaignVariant{{Name: "A", TemplateID: "1", TemplateName: "One", Weight: 50}, {Name: "B", TemplateID: "2", TemplateName: "Two", Weight: 50}}
	new := []models.CampaignVariant{{Name: "A", TemplateID: "1", TemplateName: "One", SubjectOverride: "Hi", Weight: 100}, {Name: "B", TemplateID: "2", TemplateName: "Two"}}
	want := Changes{"variant_subject.A": {"", "Hi"}, "variant.B": {"Two", ""}}
	if got := Variants(old, new); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestSecretsAndLongValues(t *testing.T) {
	c := Changes{}
	c.AddVariables("variables", `{"api_key":"old-one"}`, `{"api_key":"new-one","x":"smcp_abc"}`)
	c.Add("html", "", strings.Repeat("я", maxValueLen+1))
	for _, f := range []string{"variables.api_key", "variables.x"} {
		if c[f].New != Hidden {
			t.Errorf("%s is recorded: %v", f, c[f])
		}
	}
	if got := []rune(c["html"].New.(string)); len(got) != maxValueLen+1 || got[maxValueLen] != '…' {
		t.Errorf("long value has %d runes", len(got))
	}
}

func TestWithoutVariableValues(t *testing.T) {
	c := Changes{}
	c.Add("name", "a", "b")
	c.AddVariables("variables", `{"city":"Moscow"}`, `{"city":"Kazan","street":"Baumana"}`)
	want := Changes{"name": {"a", "b"}, "variables.city": {NotRecorded, NotRecorded}, "variables.street": {nil, NotRecorded}}
	if got := c.WithoutVariableValues(); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

package repository

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/foxzi/sendry/internal/web/db"
	"github.com/foxzi/sendry/internal/web/models"
)

func TestDeliveryRules(t *testing.T) {
	d, err := db.New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	rules := NewDeliveryRuleRepository(d.DB)
	apple := &models.DeliveryRule{Domains: []string{"icloud.com", "me.com"}, Servers: []string{"mx2"}}
	if err := rules.Save(apple); err != nil {
		t.Fatal(err)
	}
	var taken *RuleTakenError
	if err := rules.Save(&models.DeliveryRule{Domains: []string{"mac.com", "me.com"}, Servers: []string{"mx1"}}); !errors.As(err, &taken) || taken.Domain != "me.com" {
		t.Errorf("a domain of another rule: %v", err)
	}
	shop := &models.DeliveryRule{FromDomain: "shop.example", Domains: []string{"me.com"}, Servers: []string{"mx1"}, RetryOn: []string{"spam"}}
	if err := rules.Save(shop); err != nil {
		t.Errorf("the same recipients for another sender: %v", err)
	}
	if err := rules.Save(&models.DeliveryRule{FromDomain: "shop.example", RetryOn: []string{"spam"}}); err != nil {
		t.Errorf("all recipients beside one of them: %v", err)
	}
	if err := rules.Save(&models.DeliveryRule{FromDomain: "shop.example", RetryOn: []string{"technical"}}); !errors.As(err, &taken) || taken.Domain != "" {
		t.Errorf("a second rule for all recipients: %v", err)
	}
	choose := &models.DeliveryRule{FromDomain: "shop.example", Servers: []string{"mx1"}}
	if err := rules.Save(choose); err != nil {
		t.Errorf("a rule of the other kind for the same mail: %v", err)
	} else if err := rules.Delete(choose.ID); err != nil {
		t.Fatal(err)
	}
	list, err := rules.List()
	if err != nil || len(list) != 3 || list[1].FromDomain != "shop.example" || list[1].RetryOn[0] != "spam" || list[1].Servers[0] != "mx1" || len(list[2].Domains) != 0 {
		t.Fatalf("list %+v, %v", list, err)
	}
	for _, rule := range list[1:] {
		if err := rules.Delete(rule.ID); err != nil {
			t.Fatal(err)
		}
	}
	apple.Domains = []string{"me.com"} // its own domain is not taken
	if err := rules.Save(apple); err != nil {
		t.Error(err)
	}
	if err := rules.Save(&models.DeliveryRule{ID: "nope", Domains: []string{"a.example"}, Servers: []string{"mx1"}}); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("a missing rule: %v", err)
	}
	list, err = rules.List()
	if err != nil || len(list) != 1 || len(list[0].Domains) != 1 || list[0].Servers[0] != "mx2" {
		t.Fatalf("list %+v, %v", list, err)
	}

	// a launch: iCloud goes to mx2 only, the others keep the rotation
	for _, q := range []string{
		`INSERT INTO recipient_lists (id, name, source_type) VALUES ('l', 'l', 'manual')`,
		`INSERT INTO recipients (id, list_id, email, status) VALUES ('r1','l','a@me.com','active'), ('r2','l','b@me.com','active'), ('r3','l','c@me.com','active'), ('g1','l','a@gmail.com','active'), ('g2','l','b@gmail.com','active')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for _, strategy := range []string{StrategyRoundRobin, StrategyWeighted, StrategyRandom} {
		plan, err := NewRecipientRepository(d.DB).PlanLaunch(LaunchPlanSpec{
			ListID: "l", Variants: []models.CampaignVariant{{ID: "v"}}, Servers: []string{"mx1", "mx2"},
			Strategy: strategy, Weights: map[string]int{"mx1": 1, "mx2": 1},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, item := range plan.Items {
			if item.RecipientID[0] == 'r' && item.ServerName != "mx2" {
				t.Errorf("%s: %s goes through %s", strategy, item.RecipientID, item.ServerName)
			}
			if item.RecipientID[0] == 'g' {
				got[item.ServerName]++
			}
		}
		if strategy != StrategyRandom && (got["mx1"] != 1 || got["mx2"] != 1) {
			t.Errorf("%s: mail without a rule went %v", strategy, got)
		}
	}

	if err := rules.Delete(apple.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := rules.List(); len(list) != 0 {
		t.Errorf("left after delete: %v", list)
	}
}

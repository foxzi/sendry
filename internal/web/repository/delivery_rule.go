package repository

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/google/uuid"
)

// DeliveryRuleRepository stores the delivery rules.
type DeliveryRuleRepository struct {
	db *sql.DB
}

func NewDeliveryRuleRepository(db *sql.DB) *DeliveryRuleRepository {
	return &DeliveryRuleRepository{db: db}
}

// RuleTakenError: another rule of the kind is for the same sender and recipient domain.
// An empty Domain is any recipient.
type RuleTakenError struct{ Domain, RuleID string }

func (e *RuleTakenError) Error() string {
	if e.Domain == "" {
		return "another rule is already for this sender and all recipients"
	}
	return e.Domain + " is already in another rule for this sender"
}

// List returns all rules, oldest first.
func (r *DeliveryRuleRepository) List() (models.DeliveryRules, error) {
	return listDeliveryRules(r.db)
}

func listDeliveryRules(q interface {
	Query(string, ...any) (*sql.Rows, error)
}) (models.DeliveryRules, error) {
	rows, err := q.Query(`SELECT id, from_domain, domains, servers, retry_on, updated_at FROM delivery_rules ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("list delivery rules: %w", err)
	}
	defer rows.Close()

	var rules models.DeliveryRules
	for rows.Next() {
		var rule models.DeliveryRule
		var domains, servers, retryOn string
		if err := rows.Scan(&rule.ID, &rule.FromDomain, &domains, &servers, &retryOn, &rule.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan delivery rule: %w", err)
		}
		rule.Domains, rule.Servers, rule.RetryOn = FromJSON(domains), FromJSON(servers), FromJSON(retryOn)
		rules = append(rules, rule)
	}
	return rules, rows.Err()
}

// Save creates the rule when it has no ID and updates it otherwise. A rule
// overlapping another one is a *RuleTakenError, a missing rule is sql.ErrNoRows.
func (r *DeliveryRuleRepository) Save(rule *models.DeliveryRule) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("save delivery rule: %w", err)
	}
	defer tx.Rollback()

	rules, err := listDeliveryRules(tx)
	if err != nil {
		return err
	}
	for _, other := range rules {
		if other.ID == rule.ID {
			continue
		}
		if d, ok := rule.Overlaps(&other); ok {
			return &RuleTakenError{Domain: d, RuleID: other.ID}
		}
	}

	list := func(l []string) string { return ToJSON(append([]string{}, l...)) } // nil is [], not null
	now := time.Now()
	id := rule.ID
	if id == "" {
		id = uuid.New().String()
		_, err = tx.Exec(`INSERT INTO delivery_rules (id, from_domain, domains, servers, retry_on, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			id, rule.FromDomain, list(rule.Domains), list(rule.Servers), list(rule.RetryOn), now, now)
	} else {
		var res sql.Result
		res, err = tx.Exec(`UPDATE delivery_rules SET from_domain = ?, domains = ?, servers = ?, retry_on = ?, updated_at = ? WHERE id = ?`,
			rule.FromDomain, list(rule.Domains), list(rule.Servers), list(rule.RetryOn), now, id)
		if err == nil {
			if n, _ := res.RowsAffected(); n == 0 {
				return sql.ErrNoRows
			}
		}
	}
	if err != nil {
		return fmt.Errorf("save delivery rule: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("save delivery rule: %w", err)
	}
	rule.ID, rule.UpdatedAt = id, now
	return nil
}

// Delete removes the rule.
func (r *DeliveryRuleRepository) Delete(id string) error {
	if _, err := r.db.Exec(`DELETE FROM delivery_rules WHERE id = ?`, id); err != nil {
		return fmt.Errorf("delete delivery rule: %w", err)
	}
	return nil
}

package repository

import (
	"errors"
	"fmt"
	"strings"

	"github.com/foxzi/sendry/internal/web/models"
)

// Rules of campaigns shared by the campaign pages and the MCP tools.

// VariantOnWeight is the weight of an active version; any weight > 0 means
// "on", all versions are equal and how they are split is decided at the launch.
const VariantOnWeight = 1

// MaxCampaignVersions is how many versions (A and B) of the email a campaign
// has; the campaign page offers no more.
const MaxCampaignVersions = 2

// ValidateCampaignSender checks the From and Reply-To (optional) addresses of
// a campaign. The error text is shown to the user as is.
func ValidateCampaignSender(from, replyTo string) error {
	if from == "" {
		return errors.New("From Email is required")
	}
	if !strings.Contains(from, "@") {
		return errors.New("From Email is not an email address")
	}
	if replyTo != "" && !strings.Contains(replyTo, "@") {
		return errors.New("Reply-To is not an email address")
	}
	return nil
}

// VariantSubjectOverride is the subject override to store: the subject is set
// only when it differs from the one of the template.
func VariantSubjectOverride(subject, templateSubject string) string {
	subject = strings.TrimSpace(subject)
	if subject == templateSubject {
		return ""
	}
	return subject
}

// ActiveVariants returns the variants that are sent (weight > 0), in order.
func ActiveVariants(variants []models.CampaignVariant) []models.CampaignVariant {
	active := make([]models.CampaignVariant, 0, len(variants))
	for _, v := range variants {
		if v.Weight > 0 {
			active = append(active, v)
		}
	}
	return active
}

// VariantSpec is one version of a campaign as it is to be saved.
type VariantSpec struct {
	Name       string // "A", "B"
	TemplateID string
	Subject    string // override, "" = the subject of the template
	Weight     int
}

// ReplaceVariants makes specs the active variants of a campaign. Variants
// jobs have used are never changed or deleted (items point to them): they are
// switched off with weight 0 and a new one takes their place. Run it in
// InTx to make the change atomic.
func (r *CampaignRepository) ReplaceVariants(campaignID string, specs []VariantSpec) error {
	existing, err := r.GetVariants(campaignID)
	if err != nil {
		return fmt.Errorf("get variants: %w", err)
	}
	active := ActiveVariants(existing)

	// retire takes a variant out of the sending: deletes it, or switches it
	// off if jobs used it
	retire := func(v models.CampaignVariant) error {
		used, err := r.VariantInUse(v.ID)
		if err != nil {
			return fmt.Errorf("check variant: %w", err)
		}
		if !used {
			err = r.DeleteVariant(v.ID)
			if !errors.Is(err, ErrInUse) {
				return err
			}
		}
		v.Weight = 0
		return r.UpdateVariant(&v)
	}

	// A new variant is created after the existing ones, so once A is replaced
	// by a new one B has to be replaced too to stay the second
	forceNew := false
	for i, f := range specs {
		var old *models.CampaignVariant
		if i < len(active) {
			old = &active[i]
		}
		switch {
		case old != nil && !forceNew && old.TemplateID == f.TemplateID && old.SubjectOverride == f.Subject:
			if old.Weight != f.Weight {
				old.Weight = f.Weight
				if err := r.UpdateVariant(old); err != nil {
					return fmt.Errorf("update variant: %w", err)
				}
			}
			continue
		case old != nil && !forceNew:
			used, err := r.VariantInUse(old.ID)
			if err != nil {
				return fmt.Errorf("check variant: %w", err)
			}
			if !used {
				old.Name, old.TemplateID, old.SubjectOverride, old.Weight = f.Name, f.TemplateID, f.Subject, f.Weight
				if err := r.UpdateVariant(old); err != nil {
					return fmt.Errorf("update variant: %w", err)
				}
				continue
			}
			forceNew = true
			fallthrough
		case old != nil:
			if err := retire(*old); err != nil {
				return fmt.Errorf("retire variant: %w", err)
			}
		}
		v := &models.CampaignVariant{
			CampaignID:      campaignID,
			Name:            f.Name,
			TemplateID:      f.TemplateID,
			SubjectOverride: f.Subject,
			Weight:          f.Weight,
		}
		forceNew = true
		if err := r.AddVariant(v); err != nil {
			return fmt.Errorf("add variant: %w", err)
		}
	}

	// B removed, and active variants beyond A and B are switched off
	for i := len(specs); i < len(active); i++ {
		v := active[i]
		if i == 1 {
			if err := retire(v); err != nil {
				return fmt.Errorf("retire variant: %w", err)
			}
			continue
		}
		v.Weight = 0
		if err := r.UpdateVariant(&v); err != nil {
			return fmt.Errorf("switch off variant: %w", err)
		}
	}
	return nil
}

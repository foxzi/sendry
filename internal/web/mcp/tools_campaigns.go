package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	emailtpl "github.com/foxzi/sendry/internal/web/template"
	"github.com/foxzi/sendry/internal/web/tracking"
)

func (s *Server) campaignTools() []tool {
	return []tool{
		{name: "create_campaign", perm: models.MCPPermCampaigns, add: s.addCreateCampaign},
		{name: "update_campaign", perm: models.MCPPermCampaigns, add: s.addUpdateCampaign},
		{name: "set_campaign_variants", perm: models.MCPPermCampaigns, add: s.addSetCampaignVariants},
	}
}

const campaignNote = " The campaign is not sent by this tool: it is launched later and the recipient list is chosen at the launch, not stored in the campaign. Campaign variables are used in templates as {{Key}}."

// maxCampaignVarsOut and maxCampaignValueOut bound what get_campaign returns of
// stored (possibly old, unchecked) variables.
const (
	maxCampaignVarsOut  = 200
	maxCampaignValueOut = 2000
	maxCampaignTextOut  = 1000
)

// userError is a refusal the caller can act on; every other error from a
// transaction is logged and hidden behind s.internal.
type userError struct{ msg string }

func (e *userError) Error() string { return e.msg }

func userErrf(format string, a ...any) error { return &userError{fmt.Sprintf(format, a...)} }

// txError passes a user error on and hides everything else (a locked
// database, a failed commit).
func (s *Server) txError(what string, err error) error {
	var ue *userError
	if errors.As(err, &ue) {
		return err
	}
	return s.internal(what, err)
}

// ---- shared output

type campaignVariantOut struct {
	Name            string `json:"name" jsonschema:"A or B"`
	TemplateID      string `json:"template_id"`
	TemplateName    string `json:"template_name,omitempty"`
	SubjectOverride string `json:"subject_override,omitempty" jsonschema:"empty means the subject of the template is used"`
}

type getCampaignOut struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Description string               `json:"description,omitempty"`
	FromEmail   string               `json:"from_email"`
	FromName    string               `json:"from_name,omitempty"`
	ReplyTo     string               `json:"reply_to,omitempty"`
	Variables   map[string]any       `json:"variables" jsonschema:"campaign variables, used in templates as {{Key}}"`
	TrackOpens  bool                 `json:"track_opens"`
	TrackClicks bool                 `json:"track_clicks"`
	AddUTM      bool                 `json:"add_utm"`
	Variants    []campaignVariantOut `json:"variants" jsonschema:"the active template versions: one, or two for an A/B test; how an A/B test splits the audience is chosen when a job is launched"`
	JobCount    int                  `json:"job_count" jsonschema:"how many times the campaign was launched"`
	VarsBroken  bool                 `json:"variables_unreadable,omitempty" jsonschema:"the stored variables are not valid JSON; they are shown as empty, and the campaign cannot be sent properly until update_campaign sets them again"`
	Truncated   bool                 `json:"truncated,omitempty" jsonschema:"some long stored text or variable values are cut in this output"`
	Note        string               `json:"note,omitempty"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
}

// campaignDetail loads the variants and the launch count of a campaign. Stored
// text is cut to sane sizes: the panel itself sets no limits on it.
func (s *Server) campaignDetail(c *models.Campaign) (getCampaignOut, error) {
	variants, err := s.campaigns.GetVariants(c.ID)
	if err != nil {
		return getCampaignOut{}, s.internal("campaign variants", err)
	}
	jobs, err := s.jobs.CountByCampaign(c.ID)
	if err != nil {
		return getCampaignOut{}, s.internal("campaign jobs", err)
	}
	out := getCampaignOut{
		ID: c.ID, TrackOpens: c.TrackOpens, TrackClicks: c.TrackClicks, AddUTM: c.AddUTM,
		Variables: map[string]any{}, Variants: []campaignVariantOut{}, JobCount: jobs, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
	}
	cut := func(v string, n int) string {
		r, t := capText(v, n)
		out.Truncated = out.Truncated || t
		return r
	}
	out.Name, out.FromEmail, out.FromName, out.ReplyTo = cut(c.Name, maxCampaignTextOut), cut(c.FromEmail, maxCampaignTextOut), cut(c.FromName, maxCampaignTextOut), cut(c.ReplyTo, maxCampaignTextOut)
	out.Description = cut(c.Description, maxDataOut)
	if strings.TrimSpace(c.Variables) != "" {
		var vars map[string]any
		if err := json.Unmarshal([]byte(c.Variables), &vars); err != nil {
			out.VarsBroken = true
		} else {
			keys := make([]string, 0, len(vars))
			for k := range vars {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for i, k := range keys {
				if i == maxCampaignVarsOut {
					out.Truncated = true
					break
				}
				switch v := vars[k].(type) {
				case string:
					out.Variables[cut(k, maxCampaignTextOut)] = cut(v, maxCampaignValueOut)
				case nil, bool, float64:
					out.Variables[cut(k, maxCampaignTextOut)] = v
				default:
					raw, _ := json.Marshal(v)
					out.Variables[cut(k, maxCampaignTextOut)] = cut(string(raw), maxCampaignValueOut)
				}
			}
		}
	}
	for _, v := range repository.ActiveVariants(variants) {
		out.Variants = append(out.Variants, campaignVariantOut{Name: v.Name, TemplateID: v.TemplateID, TemplateName: cut(v.TemplateName, maxCampaignTextOut), SubjectOverride: cut(v.SubjectOverride, maxCampaignTextOut)})
	}
	return out, nil
}

// savedOut is the answer of a write that succeeded. When the follow-up read
// fails the change is already stored, so a minimal answer is returned instead
// of an error that would make the caller retry and duplicate the change.
func (s *Server) savedOut(c *models.Campaign, note string) getCampaignOut {
	out, err := s.campaignDetail(c)
	if err != nil {
		return getCampaignOut{
			ID: c.ID, Name: c.Name, FromEmail: c.FromEmail, Variables: map[string]any{}, Variants: []campaignVariantOut{},
			CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
			Note: strings.TrimSpace(note + " The change is saved, but the campaign could not be read back: do not repeat the call, use get_campaign to check."),
		}
	}
	out.Note = strings.TrimSpace(note)
	return out
}

// findCampaign loads a campaign or gives a user-facing error.
func (s *Server) findCampaign(id string) (*models.Campaign, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, errors.New("campaign_id is required (see list_campaigns)")
	}
	c, err := s.campaigns.GetByID(id)
	if err != nil {
		return nil, s.internal("get campaign", err)
	}
	if c == nil {
		shown, _ := capText(id, 60)
		return nil, fmt.Errorf("campaign %q not found", shown)
	}
	return c, nil
}

// hasPublicOrigin reports whether tracking and unsubscribe links can be built;
// without it the panel switches open and click tracking off. A settings load
// error counts as configured, like in the panel.
func (s *Server) hasPublicOrigin() bool {
	ts, err := s.settings.GetTrackingSettings()
	if err != nil {
		s.logger.Error("MCP: tracking settings failed", "error", err)
		return true
	}
	return tracking.ResolveBaseURL(ts.BaseURL, s.publicURL) != ""
}

const noOriginNote = "Open and click tracking stay off: the panel has no public URL (server.public_url or the tracking base URL), so tracking links cannot be built."

// ---- field checks

// checkAddress keeps control characters (header injection) and overlong text
// out of a sender address; the length is in bytes, like in repository.ValidateEmail.
func checkAddress(field, v string) error {
	if len(v) > repository.MaxEmailLen {
		return userErrf("%s is longer than %d characters", field, repository.MaxEmailLen)
	}
	if strings.ContainsFunc(v, unicode.IsControl) {
		return userErrf("%s must not contain control characters", field)
	}
	return nil
}

// checkFromEmail checks a From address the sender can really use: a bare address.
func checkFromEmail(v string) error {
	if err := repository.ValidateCampaignSender(v, ""); err != nil {
		return userErrf("%s", err.Error())
	}
	if err := checkAddress("from_email", v); err != nil {
		return err
	}
	if msg := repository.ValidateEmail(v); msg != "" {
		return userErrf("from_email is not a valid address: %s", msg)
	}
	return nil
}

// checkReplyTo checks a Reply-To: empty, a bare address or "Name <address>".
func checkReplyTo(v string) error {
	if v == "" {
		return nil
	}
	if err := repository.ValidateCampaignSender("x@x", v); err != nil {
		return userErrf("%s", err.Error())
	}
	if err := checkAddress("reply_to", v); err != nil {
		return err
	}
	if !strings.ContainsAny(v, "<>") {
		if msg := repository.ValidateEmail(v); msg != "" {
			return userErrf("reply_to is not a valid address: %s", msg)
		}
		return nil
	}
	if a, err := mail.ParseAddress(v); err != nil || !strings.Contains(a.Address, "@") {
		return userErrf("reply_to is not a valid address; use user@example.com or Name <user@example.com>")
	}
	return nil
}

// fromNameBreaks are characters that make "Name <address>" unparsable: the
// worker builds the From header by plain concatenation.
const fromNameBreaks = "\"<>()[],;:@\\"

// checkFromName checks the display name of the sender.
func checkFromName(v string) (string, error) {
	if strings.ContainsFunc(v, unicode.IsControl) {
		return "", userErrf("from_name must not contain line breaks or control characters")
	}
	if i := strings.IndexAny(v, fromNameBreaks); i >= 0 {
		return "", userErrf("from_name must not contain the character %q (the From header would break); use plain words, e.g. ACME Inc", v[i])
	}
	name, err := repository.CleanRecipientName(v)
	if err != nil {
		return "", userErrf("from_name is longer than %d characters", repository.MaxNameLen)
	}
	return name, nil
}

// checkCampaignVars applies the recipient-variable rules to campaign
// variables (names the template engine can read, text values) and returns the
// JSON the panel stores: "" for none.
func checkCampaignVars(v map[string]string) (string, error) {
	m := make(map[string]any, len(v))
	for k, val := range v {
		m[k] = val
	}
	if err := repository.CheckVariables(m); err != nil {
		return "", userErrf("variables: %s", err)
	}
	if len(v) == 0 {
		return "", nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", userErrf("variables are not valid")
	}
	return string(raw), nil
}

// checkName checks a campaign name: required, bounded.
func checkName(v string) (string, error) {
	v = strings.TrimSpace(v)
	if err := checkField("name", v); err != nil {
		return "", userErrf("%s", err)
	}
	return v, nil
}

// checkDescription checks the campaign description.
func checkDescription(v string) (string, error) {
	v = strings.TrimSpace(v)
	if err := checkField("description", v); err != nil {
		return "", userErrf("%s", err)
	}
	return v, nil
}

// checkSubjectOverride checks a version subject: one line, and it must render
// the way sending renders it.
func checkSubjectOverride(v string) error {
	if strings.ContainsFunc(v, unicode.IsControl) {
		return errors.New("contains a line break or control character")
	}
	if err := emailtpl.Analyzable(v); err != nil {
		return err
	}
	if _, err := emailtpl.RenderText("subject", v, emailtpl.BuildSampleData(v)); err != nil {
		return fmt.Errorf("does not render: %w", err)
	}
	return nil
}

type variantIn struct {
	TemplateID      string `json:"template_id" jsonschema:"template ID, from list_templates"`
	SubjectOverride string `json:"subject_override,omitempty" jsonschema:"subject for this version instead of the template's; variables like {{Name}} allowed; at most 500 characters"`
}

// buildVariants checks the versions the way the campaign page does: a
// template for each, which must exist; the subject is kept only when it
// differs from the template's. The first is A, the second B.
func (s *Server) buildVariants(in []variantIn, min int) ([]repository.VariantSpec, error) {
	if len(in) < min {
		return nil, errors.New("variants: give at least one version (template_id)")
	}
	if len(in) > repository.MaxCampaignVersions {
		return nil, fmt.Errorf("variants: a campaign has at most %d versions (A and B)", repository.MaxCampaignVersions)
	}
	specs := make([]repository.VariantSpec, 0, len(in))
	for i, v := range in {
		name := string(rune('A' + i))
		id := strings.TrimSpace(v.TemplateID)
		if id == "" {
			return nil, fmt.Errorf("variants: template_id is required for version %s", name)
		}
		subj := strings.TrimSpace(v.SubjectOverride)
		if utf8.RuneCountInString(subj) > maxSubjectLen {
			return nil, fmt.Errorf("variants: subject_override of version %s is longer than %d characters", name, maxSubjectLen)
		}
		if subj != "" {
			if err := checkSubjectOverride(subj); err != nil {
				return nil, fmt.Errorf("variants: subject_override of version %s: %w", name, err)
			}
		}
		t, err := s.templates.GetByID(id)
		if err != nil {
			return nil, s.internal("get template", err)
		}
		if t == nil {
			shown, _ := capText(id, 60)
			return nil, fmt.Errorf("variants: template %q not found for version %s (see list_templates)", shown, name)
		}
		specs = append(specs, repository.VariantSpec{
			Name: name, TemplateID: t.ID, Subject: repository.VariantSubjectOverride(subj, t.Subject), Weight: repository.VariantOnWeight,
		})
	}
	return specs, nil
}

// ---- get_campaign

type getCampaignIn struct {
	CampaignID string `json:"campaign_id" jsonschema:"ID of the campaign, from list_campaigns"`
}

func (s *Server) addGetCampaign(srv *sdk.Server, _ *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "get_campaign",
		Description: "Show one campaign: sender, variables, tracking settings, its template versions (A, and B for an A/B test) and how many times it was launched. A campaign does not hold a recipient list: that is chosen when it is launched (see list_jobs).",
		Annotations: readOnly("Show campaign"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in getCampaignIn) (*sdk.CallToolResult, getCampaignOut, error) {
		c, err := s.findCampaign(in.CampaignID)
		if err != nil {
			return nil, getCampaignOut{}, err
		}
		return nil, s.savedOut(c, ""), nil
	})
}

// ---- create_campaign

type createCampaignIn struct {
	Name        string            `json:"name" jsonschema:"campaign name, at most 200 characters"`
	Description string            `json:"description,omitempty" jsonschema:"at most 2000 characters"`
	FromEmail   string            `json:"from_email" jsonschema:"sender address; use an address of a domain that is set up for sending (see list_domains)"`
	FromName    string            `json:"from_name,omitempty" jsonschema:"sender name, at most 200 characters"`
	ReplyTo     string            `json:"reply_to,omitempty" jsonschema:"address for replies"`
	Variables   map[string]string `json:"variables,omitempty" jsonschema:"campaign variables used in templates as {{Key}}: names are letters, digits and _ (not starting with a digit), text values up to 2000 characters, at most 50"`
	TrackOpens  *bool             `json:"track_opens,omitempty" jsonschema:"count opens with a pixel; on by default when the panel has a public URL"`
	TrackClicks *bool             `json:"track_clicks,omitempty" jsonschema:"count clicks by rewriting links; on by default when the panel has a public URL"`
	AddUTM      *bool             `json:"add_utm,omitempty" jsonschema:"append utm_* parameters to tracked links; off by default"`
	Variants    []variantIn       `json:"variants,omitempty" jsonschema:"template versions: one, or two (A and B) for an A/B test. Can be given later with set_campaign_variants, but a campaign without a version cannot be launched"`
}

func (s *Server) addCreateCampaign(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "create_campaign",
		Description: "Create a campaign: the sender, variables, tracking settings and up to two template versions." + campaignNote + " Check list_campaigns first to avoid a duplicate: names need not be unique.",
		Annotations: writeTool("Create campaign", false),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in createCampaignIn) (*sdk.CallToolResult, getCampaignOut, error) {
		name, err := checkName(in.Name)
		if err != nil {
			return nil, getCampaignOut{}, err
		}
		desc, err := checkDescription(in.Description)
		if err != nil {
			return nil, getCampaignOut{}, err
		}
		fromName, err := checkFromName(in.FromName)
		if err != nil {
			return nil, getCampaignOut{}, err
		}
		c := &models.Campaign{
			Name: name, Description: desc, FromName: fromName,
			FromEmail: strings.TrimSpace(in.FromEmail), ReplyTo: strings.TrimSpace(in.ReplyTo),
			MCPCreatedBy: auth.User.ID,
		}
		if err := checkFromEmail(c.FromEmail); err != nil {
			return nil, getCampaignOut{}, err
		}
		if err := checkReplyTo(c.ReplyTo); err != nil {
			return nil, getCampaignOut{}, err
		}
		if c.Variables, err = checkCampaignVars(in.Variables); err != nil {
			return nil, getCampaignOut{}, err
		}
		specs, err := s.buildVariants(in.Variants, 0)
		if err != nil {
			return nil, getCampaignOut{}, err
		}
		// New campaigns track like the campaign page does: on when links can
		// be built, forced off when not.
		origin := s.hasPublicOrigin()
		c.TrackOpens, c.TrackClicks = origin, origin
		note := ""
		if in.TrackOpens != nil {
			c.TrackOpens = *in.TrackOpens && origin
		}
		if in.TrackClicks != nil {
			c.TrackClicks = *in.TrackClicks && origin
		}
		if !origin && (in.TrackOpens != nil && *in.TrackOpens || in.TrackClicks != nil && *in.TrackClicks) {
			note = noOriginNote
		}
		if in.AddUTM != nil {
			c.AddUTM = *in.AddUTM
		}
		err = s.campaigns.InTx(func(repo *repository.CampaignRepository) error {
			if err := repo.Create(c); err != nil {
				return err
			}
			for _, sp := range specs {
				v := &models.CampaignVariant{CampaignID: c.ID, Name: sp.Name, TemplateID: sp.TemplateID, SubjectOverride: sp.Subject, Weight: sp.Weight}
				if err := repo.AddVariant(v); err != nil {
					return err
				}
			}
			return repo.AddMCPSeen(c.ID, 0) // a new campaign starts at change 0
		})
		if err != nil {
			return nil, getCampaignOut{}, s.internal("create campaign", err)
		}
		s.auditEntity(ctx, auth, "campaign", "create", c.ID, map[string]any{"name": c.Name, "variants": len(specs)})
		return nil, s.savedOut(c, note), nil
	})
}

// ---- update_campaign

type updateCampaignIn struct {
	CampaignID  string             `json:"campaign_id" jsonschema:"ID of the campaign, from list_campaigns"`
	Name        *string            `json:"name,omitempty"`
	Description *string            `json:"description,omitempty" jsonschema:"empty text clears it"`
	FromEmail   *string            `json:"from_email,omitempty"`
	FromName    *string            `json:"from_name,omitempty" jsonschema:"empty text clears it"`
	ReplyTo     *string            `json:"reply_to,omitempty" jsonschema:"empty text clears it"`
	Variables   *map[string]string `json:"variables,omitempty" jsonschema:"replaces ALL campaign variables (send the full set); {} clears them"`
	TrackOpens  *bool              `json:"track_opens,omitempty"`
	TrackClicks *bool              `json:"track_clicks,omitempty"`
	AddUTM      *bool              `json:"add_utm,omitempty"`
}

func (s *Server) addUpdateCampaign(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "update_campaign",
		Description: "Change fields of a campaign; fields that are not given stay as they are, and only the given ones are checked. The template versions are changed with set_campaign_variants. The sender, reply-to, variables, tracking and UTM settings (and the name while add_utm is on, it is the utm_campaign value) are refused while the campaign has a launch that is scheduled and not started yet: it would take them silently, so cancel it or wait until it starts. A launch that is running or paused has these settings frozen: the change is allowed and does not affect it, only future launches (the answer says so). Name, description and the versions are always allowed." + campaignNote,
		Annotations: writeTool("Update campaign", true),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in updateCampaignIn) (*sdk.CallToolResult, getCampaignOut, error) {
		if in.Name == nil && in.Description == nil && in.FromEmail == nil && in.FromName == nil && in.ReplyTo == nil &&
			in.Variables == nil && in.TrackOpens == nil && in.TrackClicks == nil && in.AddUTM == nil {
			return nil, getCampaignOut{}, errors.New("nothing to change: give at least one field besides campaign_id")
		}
		origin := true
		if in.TrackOpens != nil || in.TrackClicks != nil {
			origin = s.hasPublicOrigin()
		}
		var fields []string
		var note string
		var trackOpensSet bool
		var saved *models.Campaign
		err := s.campaigns.InTx(func(repo *repository.CampaignRepository) error {
			id := strings.TrimSpace(in.CampaignID)
			if id == "" {
				return userErrf("campaign_id is required (see list_campaigns)")
			}
			c, err := repo.GetByID(id)
			if err != nil {
				return err
			}
			if c == nil {
				shown, _ := capText(id, 60)
				return userErrf("campaign %q not found", shown)
			}
			startSeq, err := repo.ChangeSeq(c.ID)
			if err != nil {
				return err
			}
			old := *c
			if in.Name != nil {
				if c.Name, err = checkName(*in.Name); err != nil {
					return err
				}
				fields = append(fields, "name")
			}
			if in.Description != nil {
				if c.Description, err = checkDescription(*in.Description); err != nil {
					return err
				}
				fields = append(fields, "description")
			}
			if in.FromName != nil {
				if c.FromName, err = checkFromName(*in.FromName); err != nil {
					return err
				}
				fields = append(fields, "from_name")
			}
			if in.FromEmail != nil {
				c.FromEmail = strings.TrimSpace(*in.FromEmail)
				if err := checkFromEmail(c.FromEmail); err != nil {
					return err
				}
				fields = append(fields, "from_email")
			}
			if in.ReplyTo != nil {
				c.ReplyTo = strings.TrimSpace(*in.ReplyTo)
				if err := checkReplyTo(c.ReplyTo); err != nil {
					return err
				}
				fields = append(fields, "reply_to")
			}
			if in.Variables != nil {
				if c.Variables, err = checkCampaignVars(*in.Variables); err != nil {
					return err
				}
				fields = append(fields, "variables")
			}
			if in.TrackOpens != nil {
				c.TrackOpens = *in.TrackOpens && origin
				trackOpensSet = true
				fields = append(fields, "track_opens")
			}
			if in.TrackClicks != nil {
				c.TrackClicks = *in.TrackClicks && origin
				fields = append(fields, "track_clicks")
			}
			if (in.TrackOpens != nil && *in.TrackOpens || in.TrackClicks != nil && *in.TrackClicks) && !origin {
				note = noOriginNote
			}
			if in.AddUTM != nil {
				c.AddUTM = *in.AddUTM
				fields = append(fields, "add_utm")
			}

			// A scheduled launch has not started, so it would take these
			// edits silently; one that is running or paused has them frozen.
			var live []string
			for _, f := range []struct {
				name    string
				changed bool
			}{
				{"from_email", c.FromEmail != old.FromEmail}, {"from_name", c.FromName != old.FromName},
				{"reply_to", c.ReplyTo != old.ReplyTo}, {"variables", c.Variables != old.Variables},
				{"track_opens", c.TrackOpens != old.TrackOpens}, {"track_clicks", c.TrackClicks != old.TrackClicks},
				{"add_utm", c.AddUTM != old.AddUTM},
				{"name (it is the utm_campaign value while add_utm is on)", c.Name != old.Name && (c.AddUTM || old.AddUTM)},
			} {
				if f.changed {
					live = append(live, f.name)
				}
			}
			if len(live) > 0 {
				unfinished, err := repo.UnfinishedJobs(c.ID)
				if err != nil {
					return err
				}
				var list []string
				for _, j := range unfinished {
					if j.Status == "scheduled" {
						list = append(list, "job "+j.ID)
					}
				}
				if len(list) > 5 {
					list = append(list[:5], fmt.Sprintf("and %d more", len(list)-5))
				}
				if len(list) > 0 {
					return userErrf("not changed: %s would alter the mail of launches that are scheduled and not started yet (%s). Cancel them or wait until they start, then repeat the call. Name, description and the template versions can be changed meanwhile",
						strings.Join(live, ", "), strings.Join(list, ", "))
				}
			}
			if err := repo.Update(c); err != nil {
				return err
			}
			if err := repo.AddMCPSeen(c.ID, startSeq); err != nil {
				return err
			}
			saved = c
			return nil
		})
		if err != nil {
			return nil, getCampaignOut{}, s.txError("update campaign", err)
		}
		// Launches that have not started yet carry the pixel as set now.
		if trackOpensSet {
			if err := s.jobs.SetScheduledTrackOpens(saved.ID, saved.TrackOpens); err != nil {
				s.logger.Error("MCP: tracking of scheduled jobs not updated", "campaign_id", saved.ID, "error", err)
			}
		}
		s.auditEntity(ctx, auth, "campaign", "update", saved.ID, map[string]any{"fields": fields})
		return nil, s.savedOut(saved, strings.TrimSpace(note+" "+s.launchNote(saved.ID))), nil
	})
}

// launchNote tells that a change of the campaign does not reach a launch in
// progress, which froze the campaign settings when it sent its first email.
// A scheduled launch has not started and takes the edited settings.
func (s *Server) launchNote(campaignID string) string {
	jobs, err := s.campaigns.UnfinishedJobs(campaignID)
	if err != nil {
		s.logger.Error("MCP: unfinished jobs of a campaign not read", "campaign_id", campaignID, "error", err)
		return ""
	}
	var active, scheduled []string
	for _, j := range jobs {
		if j.Status == "scheduled" {
			scheduled = append(scheduled, j.ID)
		} else {
			active = append(active, fmt.Sprintf("%s (%s)", j.ID, j.Status))
		}
	}
	list := func(ids []string) string {
		if len(ids) > 5 {
			return strings.Join(ids[:5], ", ") + fmt.Sprintf(" and %d more", len(ids)-5)
		}
		return strings.Join(ids, ", ")
	}
	var parts []string
	if len(active) > 0 {
		parts = append(parts, "The campaign has a launch in progress: job "+list(active)+". This change does not affect it (its sender, subject, variables, Reply-To, tracking and UTM settings are frozen), only future launches.")
	}
	if len(scheduled) > 0 {
		parts = append(parts, "Scheduled job "+list(scheduled)+" has not started: it will use the new sender, Reply-To, variables, tracking and UTM settings, but changes of the subject or the template versions do not reach it, it has to be rescheduled for that.")
	}
	return strings.Join(parts, " ")
}

// ---- set_campaign_variants

type setVariantsIn struct {
	CampaignID string      `json:"campaign_id" jsonschema:"ID of the campaign, from list_campaigns"`
	Variants   []variantIn `json:"variants" jsonschema:"the template versions the campaign should have: one, or two (A and B) for an A/B test. Replaces the current ones"`
}

func (s *Server) addSetCampaignVariants(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "set_campaign_variants",
		Description: "Set the template versions of a campaign: one version, or two (A and B) for an A/B test; the list replaces the current versions, in order. A version a past launch used is kept for the history of that launch, switched off, and a new one takes its place. Each version may override the template's subject; a launch that is running or paused keeps the subjects it froze when it started, and a scheduled one keeps its versions until it is rescheduled." + campaignNote,
		Annotations: writeTool("Set campaign versions", true),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in setVariantsIn) (*sdk.CallToolResult, getCampaignOut, error) {
		c, err := s.findCampaign(in.CampaignID)
		if err != nil {
			return nil, getCampaignOut{}, err
		}
		specs, err := s.buildVariants(in.Variants, 1)
		if err != nil {
			return nil, getCampaignOut{}, err
		}
		err = s.campaigns.InTx(func(repo *repository.CampaignRepository) error {
			start, err := repo.ChangeSeq(c.ID)
			if err != nil {
				return err
			}
			if err := repo.ReplaceVariants(c.ID, specs); err != nil {
				return err
			}
			return repo.AddMCPSeen(c.ID, start)
		})
		if err != nil {
			return nil, getCampaignOut{}, s.internal("set campaign variants", err)
		}
		ids := make([]string, len(specs))
		for i, sp := range specs {
			ids[i] = sp.TemplateID
		}
		s.auditEntity(ctx, auth, "campaign", "variants_update", c.ID, map[string]any{"variants": len(specs), "template_ids": ids})
		return nil, s.savedOut(c, s.launchNote(c.ID)), nil
	})
}

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/tracking"
)

// The launch group: a full send to a whole list, and the actions that let a
// job send more mail (resume, retry, winner). They work on any job, as in the
// panel; the rule for all of them is the person's explicit yes (consentRule).
// The server cannot check that a person said yes, so the tool texts demand it
// and preview_launch and get_job give what to show.
const (
	// defaultABPercent and defaultABWaitHours are the launch form's defaults.
	defaultABPercent   = 50
	defaultABWaitHours = 5
	maxABWaitHours     = repository.MaxABWaitDays * 24
	maxLaunchNameLen   = 200
	// maxScheduleAhead limits how far ahead a launch is scheduled through MCP.
	maxScheduleAhead = 30 * 24 * time.Hour
)

func (s *Server) launchTools() []tool {
	return []tool{
		{name: "preview_launch", perm: models.MCPPermLaunch, add: s.addPreviewLaunch},
		{name: "launch_campaign", perm: models.MCPPermLaunch, add: s.addLaunchCampaign},
		{name: "resume_job", perm: models.MCPPermLaunch, add: s.addResumeJob},
		{name: "retry_failed", perm: models.MCPPermLaunch, add: s.addRetryFailed},
		{name: "send_ab_winner", perm: models.MCPPermLaunch, add: s.addSendABWinner},
	}
}

func destructive(title string) *sdk.ToolAnnotations {
	return &sdk.ToolAnnotations{Title: title, DestructiveHint: ptr(true), OpenWorldHint: ptr(true)}
}

// ---- inputs

type launchABIn struct {
	Percent   int    `json:"percent,omitempty" jsonschema:"share of the list the versions are tested on, 5 to 95; 50 by default. The rest waits for the winner"`
	Metric    string `json:"metric" jsonschema:"how the winner is picked: opens or clicks (it must be tracked in the campaign)"`
	Manual    bool   `json:"manual,omitempty" jsonschema:"true: a person (or send_ab_winner) picks the winner; false: it is picked automatically after wait_hours"`
	WaitHours int    `json:"wait_hours,omitempty" jsonschema:"automatic pick only: hours to wait after the test part is sent, 1 to 720; 5 by default"`
}

type launchIn struct {
	CampaignID  string      `json:"campaign_id" jsonschema:"campaign to send, from list_campaigns"`
	ListID      string      `json:"list_id" jsonschema:"recipient list, from list_recipient_lists; a list created or changed through MCP must be marked as reviewed by a person in the panel first"`
	Servers     []string    `json:"servers,omitempty" jsonschema:"MTA servers to send through; all configured ones by default"`
	Strategy    string      `json:"strategy,omitempty" jsonschema:"how recipients are spread over servers: round_robin (default), random or weighted (by the configured server weights)"`
	ScheduledAt string      `json:"scheduled_at,omitempty" jsonschema:"start later: RFC3339 time with an offset, for example 2026-12-25T09:00:00+03:00; it must be in the future. Empty: start at once"`
	AB          *launchABIn `json:"ab_test,omitempty" jsonschema:"A/B test of two template versions: test on a part of the list, then the winner goes to the rest"`
}

// ---- preparing a launch (shared by the preview and the launch)

type launchPrep struct {
	c           *models.Campaign
	variants    []models.CampaignVariant
	subjects    []string // per variant, the subject sent
	templates   []*models.Template
	domain      *models.Domain // of the sender; nil: not managed in the panel
	domainErr   error          // why domain is nil
	list        *models.RecipientList
	servers     []string
	strategy    string
	scheduledAt *time.Time
	abIn        *repository.ABInput
	ab          models.ABTest
	origin      bool
}

// prepareLaunch checks the inputs of a launch the way the panel's launch form
// does and loads what it is made of. Mistakes of the inputs are errors; what
// depends on the state (recipients, review, unfinished launches) is checked by
// the callers.
func (s *Server) prepareLaunch(in launchIn) (*launchPrep, error) {
	names := s.mtaNames()
	if len(names) == 0 {
		return nil, userErrf("no MTA server is configured, nothing can be sent")
	}
	p := &launchPrep{servers: names}
	if len(in.Servers) > 0 {
		p.servers = nil
		for _, n := range in.Servers {
			n = strings.TrimSpace(n)
			if !slices.Contains(names, n) {
				shown, _ := capText(n, 60)
				return nil, userErrf("server %q not found; configured: %s", shown, strings.Join(names, ", "))
			}
			if !slices.Contains(p.servers, n) {
				p.servers = append(p.servers, n)
			}
		}
	}
	// the panel writes the strategy with a dash; both spellings are accepted
	p.strategy = strings.ReplaceAll(strings.ToLower(strings.TrimSpace(in.Strategy)), "_", "-")
	if p.strategy == "" {
		p.strategy = repository.StrategyRoundRobin
	}
	if !repository.ValidStrategy(p.strategy) {
		return nil, userErrf("strategy: use round_robin, random or weighted")
	}
	if v := strings.TrimSpace(in.ScheduledAt); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return nil, userErrf("scheduled_at: use RFC3339 with an offset, for example 2026-12-25T09:00:00+03:00")
		}
		if !t.After(time.Now()) {
			return nil, userErrf("scheduled_at must be in the future; leave it empty to start at once")
		}
		if t.After(time.Now().Add(maxScheduleAhead)) {
			return nil, userErrf("scheduled_at must be within the next 30 days; for a later start ask a person to schedule it in the panel")
		}
		t = t.UTC()
		p.scheduledAt = &t
	}

	var err error
	if p.c, err = s.findCampaign(in.CampaignID); err != nil {
		return nil, err
	}
	if err := checkFromEmail(p.c.FromEmail); err != nil {
		return nil, userErrf("the campaign has no usable sender (%s); fix it with update_campaign", err)
	}
	if p.domain, p.domainErr = s.senderDomain(p.c.FromEmail); p.domainErr != nil && !isUserError(p.domainErr) {
		return nil, p.domainErr
	}
	variants, err := s.campaigns.GetVariants(p.c.ID)
	if err != nil {
		return nil, s.internal("campaign variants", err)
	}
	p.variants = repository.ActiveVariants(variants)
	if len(p.variants) == 0 {
		return nil, userErrf("the campaign has no template version; add one with set_campaign_variants")
	}
	for _, v := range p.variants {
		t, err := s.templates.GetByID(v.TemplateID)
		if err != nil {
			return nil, s.internal("get template", err)
		}
		if t == nil {
			return nil, userErrf("the template of version %s no longer exists", capName(v.Name))
		}
		subject := t.Subject
		if o := strings.TrimSpace(v.SubjectOverride); o != "" {
			subject = o
		}
		p.templates = append(p.templates, t)
		p.subjects = append(p.subjects, cleanText(subject, 300))
	}
	if p.list, err = s.findList(in.ListID); err != nil {
		return nil, err
	}
	p.origin = s.hasPublicOrigin()

	if in.AB != nil {
		ab := repository.ABInput{Percent: in.AB.Percent, Metric: strings.ToLower(strings.TrimSpace(in.AB.Metric)), Manual: in.AB.Manual}
		if ab.Percent == 0 {
			ab.Percent = defaultABPercent
		}
		if !ab.Manual {
			wait := in.AB.WaitHours
			if wait == 0 {
				wait = defaultABWaitHours
			}
			if wait < 1 || wait > maxABWaitHours {
				return nil, userErrf("ab_test.wait_hours: 1 to %d hours", maxABWaitHours)
			}
			ab.Days, ab.Hours = wait/24, wait%24
		}
		if e := repository.CheckABTest(p.c, len(p.variants), ab, p.origin); e != nil {
			return nil, userErrf("ab_test: %s", e.Message)
		}
		p.abIn = &ab
		p.ab = repository.NewABTest(ab)
	}
	return p, nil
}

// plan builds the items of the launch from the list as it is now.
func (s *Server) plan(p *launchPrep) (*repository.LaunchPlan, error) {
	return s.recipient.PlanLaunch(repository.LaunchPlanSpec{
		ListID: p.list.ID, From: p.c.FromEmail, Variants: p.variants, Servers: p.servers, Strategy: p.strategy,
		Weights: s.weights, AB: p.ab,
	})
}

// ---- preview_launch

type launchVersionOut struct {
	Version    string `json:"version"`
	Template   string `json:"template"`
	Subject    string `json:"subject"`
	Weight     int    `json:"weight"`
	Recipients int    `json:"recipients" jsonschema:"how many people get this version now (with an A/B test: in the test part)"`
}

type launchPilotInfo struct {
	JobID  string    `json:"job_id"`
	Date   time.Time `json:"date"`
	Status string    `json:"status"`
	List   string    `json:"list"`
	Sent   int       `json:"sent" jsonschema:"delivered"`
	Queued int       `json:"queued" jsonschema:"accepted by the mail server, not delivered yet"`
	Failed int       `json:"failed"`
	Total  int       `json:"recipients"`
}

type launchABOut struct {
	Metric        string `json:"metric"`
	Manual        bool   `json:"manual"`
	WaitHours     int    `json:"wait_hours,omitempty"`
	TestPercent   int    `json:"test_percent"`
	TestRecipient int    `json:"test_recipients" jsonschema:"recipients in the test part, split evenly between the versions"`
	HeldRecipient int    `json:"held_recipients" jsonschema:"recipients of the final part, who wait for the winner"`
}

type previewLaunchOut struct {
	Summary             string             `json:"summary" jsonschema:"what will be sent, to how many and when; show it to the person as it is"`
	CanLaunch           bool               `json:"can_launch" jsonschema:"false while blockers is not empty"`
	Blockers            []string           `json:"blockers" jsonschema:"reasons the launch would be refused now"`
	Warnings            []string           `json:"warnings"`
	Recipients          int                `json:"recipients" jsonschema:"active recipients that get the email"`
	SkippedUnsubscribed int                `json:"skipped_unsubscribed"`
	Campaign            string             `json:"campaign"`
	FromName            string             `json:"from_name,omitempty"`
	FromEmail           string             `json:"from_email"`
	ReplyTo             string             `json:"reply_to,omitempty"`
	Versions            []launchVersionOut `json:"versions"`
	TrackOpens          bool               `json:"track_opens"`
	TrackClicks         bool               `json:"track_clicks"`
	AddUTM              bool               `json:"add_utm"`
	List                string             `json:"list"`
	ListAccepted        bool               `json:"list_accepted" jsonschema:"false: the list was changed through MCP and a person has not marked it as reviewed, so the launch is refused"`
	Servers             []string           `json:"servers"`
	Strategy            string             `json:"strategy"`
	Start               string             `json:"start" jsonschema:"now, or the scheduled time"`
	AB                  *launchABOut       `json:"ab_test,omitempty"`
	LastPilot           *launchPilotInfo   `json:"last_pilot,omitempty" jsonschema:"the latest pilot that sent at least one email"`
	UnfinishedJob       string             `json:"unfinished_job,omitempty"`
}

func (s *Server) addPreviewLaunch(srv *sdk.Server, _ *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "preview_launch",
		Description: "Show what a full launch of a campaign to a recipient list would do, WITHOUT sending or storing anything: the campaign, sender, each template version with its subject, tracking, the list, " +
			"how many active recipients get the email and how many unsubscribed are skipped, servers, start time, the A/B split, the latest pilot, " +
			"blockers (why the launch would be refused now) and warnings (a sender domain that is not in production mode, a pilot that is missing, failed or showed another email than the one to be sent). It takes the same inputs as launch_campaign. " +
			"Show the `summary` to the person, warnings included, and ask whether to send; do it before every launch_campaign. Recipient addresses are not shown.",
		Annotations: readOnly("Preview launch"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in launchIn) (*sdk.CallToolResult, previewLaunchOut, error) {
		p, err := s.prepareLaunch(in)
		if err != nil {
			return nil, previewLaunchOut{}, err
		}
		out := previewLaunchOut{
			Blockers: []string{}, Warnings: []string{}, Campaign: capName(p.c.Name), FromName: capName(p.c.FromName), FromEmail: capName(p.c.FromEmail), ReplyTo: capName(p.c.ReplyTo),
			TrackOpens: p.c.TrackOpens && p.origin, TrackClicks: p.c.TrackClicks && p.origin, AddUTM: p.c.AddUTM,
			List: capName(p.list.Name), ListAccepted: !repository.NeedsReviewOf(p.list), Servers: p.servers, Strategy: p.strategy, Start: "now",
		}
		if p.scheduledAt != nil {
			out.Start = p.scheduledAt.Format(time.RFC3339)
		}
		if p.domain == nil {
			out.Blockers = append(out.Blockers, p.domainErr.Error())
		} else if w := domainWarning(p.domain); w != "" {
			out.Warnings = append(out.Warnings, w)
		}
		if !out.ListAccepted {
			out.Blockers = append(out.Blockers, "the list was created or changed through MCP and a person has not marked it as reviewed: ask a person to open the list in the panel and press \"Mark as reviewed\"")
		}
		jobID, status, err := s.jobs.UnfinishedJob(p.c.ID)
		if err != nil {
			return nil, previewLaunchOut{}, s.internal("unfinished job", err)
		}
		if jobID != "" {
			out.UnfinishedJob = jobID
			out.Blockers = append(out.Blockers, fmt.Sprintf("the campaign already has a launch that is %s (job %s): wait until it finishes, or cancel it with cancel_job if the person wants that", status, jobID))
		}

		plan, err := s.plan(p)
		var abErr *repository.ABTestError
		switch {
		case errors.Is(err, repository.ErrNoActiveRecipients):
			out.Blockers = append(out.Blockers, "the recipient list has no active recipients")
		case errors.As(err, &abErr):
			out.Blockers = append(out.Blockers, abErr.Message)
		case err != nil:
			return nil, previewLaunchOut{}, s.internal("plan launch", err)
		}
		perVersion := map[string]int{}
		held := 0
		if plan != nil {
			out.Recipients, out.SkippedUnsubscribed = plan.Recipients, plan.Unsubscribed
			for _, it := range plan.Items {
				switch it.Status {
				case models.JobItemStatusHeld:
					held++
				case models.JobItemStatusSkipped:
				default:
					perVersion[it.VariantID]++
				}
			}
		}
		for i, v := range p.variants {
			out.Versions = append(out.Versions, launchVersionOut{
				Version: capName(v.Name), Template: capName(v.TemplateName), Subject: p.subjects[i], Weight: v.Weight, Recipients: perVersion[v.ID],
			})
		}
		if p.abIn != nil {
			ab := &launchABOut{Metric: p.ab.Metric, Manual: p.ab.Manual, TestPercent: p.ab.TestPercent, HeldRecipient: held}
			if !p.ab.Manual {
				ab.WaitHours = p.ab.WaitMinutes / 60
			}
			for _, n := range perVersion {
				ab.TestRecipient += n
			}
			out.AB = ab
		}

		var pilotWarnings []string
		if out.LastPilot, pilotWarnings, err = s.pilotReport(p); err != nil {
			return nil, previewLaunchOut{}, err
		}
		out.Warnings = append(out.Warnings, pilotWarnings...)
		if len(p.variants) > 1 && p.abIn == nil {
			out.Warnings = append(out.Warnings, "the campaign has two versions and no A/B test: they are split evenly between all recipients")
		}
		out.CanLaunch = len(out.Blockers) == 0
		out.Summary = previewSummary(out)
		return nil, out, nil
	})
}

func capName(s string) string { return cleanText(s, maxLaunchNameLen) }

// cleanText makes a text of the panel safe to show in a summary: control
// characters (newlines, escapes) become spaces and the length is capped.
func cleanText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	shown, cut := capText(s, max)
	if cut {
		shown += "…"
	}
	return shown
}

// frozenTemplates is the template sources to freeze with a launch, with the
// links numbered as the worker does.
func (p *launchPrep) frozenTemplates() []repository.FrozenTemplate {
	var out []repository.FrozenTemplate
	for i, v := range p.variants {
		t := p.templates[i]
		html := tracking.NumberLinks(t.HTML)
		out = append(out, repository.FrozenTemplate{
			Snapshot: &models.JobVariantSnapshot{VariantID: v.ID, VariantName: v.Name, TemplateID: t.ID, TemplateVersion: t.CurrentVersion, HTML: html, Links: tracking.ExtractLinks(html)},
			Source:   &models.JobVariantTemplate{VariantID: v.ID, TemplateID: t.ID, TemplateVersion: t.CurrentVersion, Subject: t.Subject, Preheader: t.Preheader, HTML: html, Text: t.Text},
		})
	}
	return out
}

func previewSummary(o previewLaunchOut) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Campaign %q, from %q <%q>", o.Campaign, o.FromName, o.FromEmail)
	if o.ReplyTo != "" {
		fmt.Fprintf(&b, ", Reply-To %q", o.ReplyTo)
	}
	b.WriteString(".\n")
	for _, v := range o.Versions {
		fmt.Fprintf(&b, "Version %q: template %q, subject %q", v.Version, v.Template, v.Subject)
		if o.AB == nil && len(o.Versions) > 1 {
			fmt.Fprintf(&b, ", %d recipients", v.Recipients)
		} else if o.AB != nil {
			fmt.Fprintf(&b, ", %d recipients in the test part", v.Recipients)
		}
		b.WriteString(".\n")
	}
	fmt.Fprintf(&b, "Tracking: opens %s, clicks %s, UTM tags %s.\n", onOff(o.TrackOpens), onOff(o.TrackClicks), onOff(o.AddUTM))
	fmt.Fprintf(&b, "List %q: %d active recipients will get the email (%d unsubscribed are skipped)", o.List, o.Recipients, o.SkippedUnsubscribed)
	if o.ListAccepted {
		b.WriteString("; the list is accepted.\n")
	} else {
		b.WriteString("; the list is NOT accepted: it needs a person's review.\n")
	}
	fmt.Fprintf(&b, "Servers: %s, strategy %s. Start: %s.\n", strings.Join(o.Servers, ", "), o.Strategy, o.Start)
	if a := o.AB; a != nil {
		wait := "a person picks the winner"
		if !a.Manual {
			wait = fmt.Sprintf("the winner is picked automatically %d hour(s) after the test part is sent", a.WaitHours)
		}
		fmt.Fprintf(&b, "A/B test by %s: %d%% of the list (%d recipients) is the test part, %d recipients wait for the winner; %s.\n", a.Metric, a.TestPercent, a.TestRecipient, a.HeldRecipient, wait)
	}
	if p := o.LastPilot; p != nil {
		fmt.Fprintf(&b, "Latest pilot: %s, list %q, %s: %d delivered, %d waiting, %d failed.\n", p.Date.Format("2006-01-02 15:04 MST"), p.List, p.Status, p.Sent, p.Queued, p.Failed)
	}
	for _, w := range o.Warnings {
		fmt.Fprintf(&b, "Warning: %s.\n", w)
	}
	for _, x := range o.Blockers {
		fmt.Fprintf(&b, "BLOCKED: %s.\n", x)
	}
	return strings.TrimSpace(b.String())
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

// ---- launch_campaign

type launchCampaignOut struct {
	JobID               string   `json:"job_id" jsonschema:"follow it with get_job"`
	Status              string   `json:"status" jsonschema:"running, or scheduled for a later start"`
	Recipients          int      `json:"recipients"`
	SkippedUnsubscribed int      `json:"skipped_unsubscribed,omitempty"`
	Servers             []string `json:"servers"`
	ScheduledAt         string   `json:"scheduled_at,omitempty"`
	Note                string   `json:"note"`
}

// launchRefusal turns a refused launch into the answer to the caller.
func (s *Server) launchRefusal(auth *models.MCPAuth, ref *repository.LaunchRefused) error {
	switch ref.Reason {
	case repository.LaunchUnfinished:
		return s.refused(auth, "launch_campaign", "launch unfinished", userErrf("the campaign already has a launch that is %s (job %s); wait until it finishes, or cancel it with cancel_job if the person wants that", ref.Status, ref.JobID))
	case repository.LaunchListFromMCP:
		return s.refused(auth, "launch_campaign", "list from MCP", userErrf("this list was created or changed through MCP and is not accepted until a person has checked it. Ask a person to open the list page in the panel and press \"Mark as reviewed\"; you cannot do this yourself, and a later change of the list through MCP needs a new review"))
	}
	return s.internal("launch campaign", ref)
}

func (s *Server) addLaunchCampaign(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "launch_campaign",
		Description: "FULL LAUNCH of a campaign: REAL EMAILS TO ALL ACTIVE RECIPIENTS of a recipient list (unsubscribed, bounced, complained and blocked addresses are skipped), starting at once or at scheduled_at. " +
			"THIS CANNOT BE UNDONE once the emails are sent: pause_job and cancel_job stop only what has not been sent yet, and cancel_job also drops a scheduled launch before it starts. " +
			"ALWAYS call preview_launch first with the same inputs and show its summary. " + consentRule +
			"If the campaign, a template or the list changed since the preview, or some time passed, preview and ask again: the launch takes them as they are now. " +
			"The launch is refused, and nothing is stored, if the sender domain is not managed in the panel, " +
			"if the list was created or changed through MCP and a person has not marked it as reviewed in the panel, or if the campaign has another launch that is scheduled, running or paused. " +
			"The campaign settings and the templates are frozen at launch, scheduled launches too, so later edits do not change the mail. scheduled_at is at most 30 days ahead. " +
			"The A/B test, servers and strategy work as in the panel's launch form. Follow the run with get_job.",
		Annotations: destructive("Launch campaign"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in launchIn) (*sdk.CallToolResult, launchCampaignOut, error) {
		p, err := s.prepareLaunch(in)
		if err != nil {
			return nil, launchCampaignOut{}, err
		}
		if p.domain == nil {
			return nil, launchCampaignOut{}, p.domainErr
		}
		plan, err := s.plan(p)
		var abErr *repository.ABTestError
		switch {
		case errors.Is(err, repository.ErrNoActiveRecipients):
			return nil, launchCampaignOut{}, userErrf("the recipient list has no active recipients")
		case errors.As(err, &abErr):
			return nil, launchCampaignOut{}, userErrf("ab_test: %s", abErr.Message)
		case err != nil:
			return nil, launchCampaignOut{}, s.internal("plan launch", err)
		}
		serversJSON, _ := json.Marshal(p.servers)
		job := &models.SendJob{
			CampaignID: p.c.ID, RecipientListID: p.list.ID, Servers: string(serversJSON), Strategy: p.strategy,
			ScheduledAt: p.scheduledAt, AB: p.ab, MCPUserID: auth.User.ID,
			TrackOpens: p.c.TrackOpens && p.origin, // no pixel without the public origin
		}
		// The rules are checked in the transaction that stores the job, so two
		// calls at once cannot both pass; a refusal stores nothing.
		// the campaign settings and template sources are frozen in the
		// same transaction, so an edit before the first email changes nothing
		err = s.jobs.LaunchJobFrozen(job, plan.Items, plan.Unsubscribed, &repository.LaunchGuard{OneAtATime: true, ListNotFromMCP: true},
			&repository.LaunchFreeze{Templates: p.frozenTemplates()})
		if err != nil {
			var ref *repository.LaunchRefused
			if errors.As(err, &ref) {
				return nil, launchCampaignOut{}, s.launchRefusal(auth, ref)
			}
			return nil, launchCampaignOut{}, s.txError("launch campaign", err)
		}
		details := map[string]any{
			"job_id": job.ID, "recipients": plan.Recipients, "pilot": false, "list_id": p.list.ID, "servers": p.servers,
			"scheduled_at": nil, "ab": nil,
		}
		out := launchCampaignOut{
			JobID: job.ID, Status: job.Status, Recipients: plan.Recipients, SkippedUnsubscribed: plan.Unsubscribed, Servers: p.servers,
			Note: "The launch is running with the campaign settings and templates as they are now: the worker sends the emails now. Follow it with get_job; pause_job stops it.",
		}
		if p.scheduledAt != nil {
			details["scheduled_at"] = p.scheduledAt.Format(time.RFC3339)
			out.ScheduledAt = p.scheduledAt.Format(time.RFC3339)
			out.Note = "The launch is scheduled: the worker starts it at that time. cancel_job drops it before that; pause_job works once it runs."
		}
		if w := domainWarning(p.domain); w != "" {
			out.Note += " Warning: " + w + "."
		}
		if p.abIn != nil {
			details["ab"] = map[string]any{"percent": p.ab.TestPercent, "metric": p.ab.Metric, "manual": p.ab.Manual, "wait_minutes": p.ab.WaitMinutes}
		}
		s.auditEntity(ctx, auth, "campaign", "send", p.c.ID, details)
		return nil, out, nil
	})
}

// ---- resume_job, retry_failed, send_ab_winner

type jobActionIn struct {
	JobID       string `json:"job_id" jsonschema:"ID of the job, from list_jobs"`
	ConfirmCode string `json:"confirm_code,omitempty" jsonschema:"the code from the warning of the previous refused call of this tool; pass it only after the person saw the warning and explicitly agreed"`
}

type sendWinnerIn struct {
	JobID       string `json:"job_id" jsonschema:"ID of the running or paused job with an A/B test, from get_job"`
	VariantID   string `json:"variant_id" jsonschema:"the version to send to the rest: variant_id from the ab results of get_job"`
	ConfirmCode string `json:"confirm_code,omitempty" jsonschema:"the code from the warning of the previous refused call of this tool; pass it only after the person saw the warning and explicitly agreed"`
}

type jobActionOut struct {
	JobID    string `json:"job_id"`
	Campaign string `json:"campaign,omitempty"`
	Status   string `json:"status" jsonschema:"the status the job has now"`
	Emails   int64  `json:"emails" jsonschema:"how many emails the action released to be sent"`
	Note     string `json:"note"`
}

const anyJob = "It works on any job, launched in the panel or through MCP, by any user, as the panel does. "

func (s *Server) jobErr(err error, wrongStatus string) error {
	var se *repository.JobStatusError
	switch {
	case errors.Is(err, repository.ErrJobNotFound):
		return userErrf("job not found")
	case errors.As(err, &se):
		return userErrf("the job is %s: %s", se.Status, wrongStatus)
	}
	return nil
}

func (s *Server) jobAction(ctx context.Context, auth *models.MCPAuth, action, id string, released int64, from string, extra map[string]any) jobActionOut {
	job, err := s.jobs.GetByID(id)
	if err != nil || job == nil {
		if err != nil {
			s.logger.Error("MCP: job lookup after change failed", "job_id", id, "error", err)
		}
		job = &models.SendJob{ID: id}
	}
	d := map[string]any{"campaign_id": job.CampaignID, "from": from, "to": job.Status, "emails": released}
	for k, v := range extra {
		d[k] = v
	}
	if action == "ab_winner" {
		// like the panel: logged under the campaign, the job in the details
		d["job_id"] = id
		s.auditEntity(ctx, auth, "campaign", action, job.CampaignID, d)
	} else {
		s.auditEntity(ctx, auth, "job", action, id, d)
	}
	return jobActionOut{JobID: id, Campaign: job.CampaignName, Status: job.Status, Emails: released}
}

func (s *Server) addResumeJob(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "resume_job",
		Description: "Resume a PAUSED send job: the worker goes on sending its remaining emails, REAL MAIL that cannot be recalled. " + anyJob +
			"A scheduled job is not resumed (it starts by itself). " +
			"With an automatic A/B test the resume can also send the held final part (the worker picks the winner by itself); a manual test's held items wait for send_ab_winner. " +
			"Call get_job first: will_send_on_resume is how many emails go out. " + foreignJob + consentRule,
		Annotations: destructive("Resume job"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in jobActionIn) (*sdk.CallToolResult, jobActionOut, error) {
		id := strings.TrimSpace(in.JobID)
		if id == "" {
			return nil, jobActionOut{}, errors.New("job_id is required (see list_jobs)")
		}
		foreign, err := s.confirmForeignJob(auth, "resume_job", id, in.ConfirmCode, []string{"paused"},
			func(job *models.SendJob, st models.JobStats) (string, any, error) {
				n, err := s.jobs.WillSendOnResume(id)
				if err != nil {
					return "", nil, s.internal("resume count", err)
				}
				return fmt.Sprintf("It was paused, maybe for a reason; resuming sends %d real email(s).", n), n, nil
			})
		if err != nil {
			return nil, jobActionOut{}, err
		}
		// for the answer only; counted while the job is still paused
		n, err := s.jobs.WillSendOnResume(id)
		if err != nil {
			return nil, jobActionOut{}, s.internal("resume count", err)
		}
		tr, err := s.jobs.ResumeJob(id)
		if err != nil {
			if e := s.jobErr(err, "only a paused job can be resumed (a scheduled job starts by itself); use get_job to see its state"); e != nil {
				return nil, jobActionOut{}, e
			}
			return nil, jobActionOut{}, s.internal("resume job", err)
		}
		out := s.jobAction(ctx, auth, "resume", id, int64(n), tr.From, foreignDetails(foreign))
		out.Note = "The job is running again: the worker sends the remaining emails now. Follow it with get_job; pause_job stops it."
		return nil, out, nil
	})
}

func (s *Server) addRetryFailed(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "retry_failed",
		Description: "Send the FAILED emails of a completed or failed job again: they are reset to pending and the job runs again. REAL MAIL to the recipients whose delivery failed. " + anyJob +
			"The retry resends the email the job was launched with (its frozen sender, settings and templates), not the current campaign or templates, even when nothing was delivered. " +
			"Call get_job first: delivery.failed is how many emails go out. " + foreignJob + consentRule,
		Annotations: destructive("Retry failed emails"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in jobActionIn) (*sdk.CallToolResult, jobActionOut, error) {
		id := strings.TrimSpace(in.JobID)
		if id == "" {
			return nil, jobActionOut{}, errors.New("job_id is required (see list_jobs)")
		}
		foreign, err := s.confirmForeignJob(auth, "retry_failed", id, in.ConfirmCode, []string{"completed", "failed"},
			func(job *models.SendJob, st models.JobStats) (string, any, error) {
				if st.Failed == 0 {
					return "", nil, nil
				}
				return fmt.Sprintf("The retry sends %d real email(s) again.", st.Failed), st.Failed, nil
			})
		if err != nil {
			return nil, jobActionOut{}, err
		}
		job, _ := s.jobs.GetByID(id)
		from := ""
		if job != nil {
			from = job.Status
		}
		n, err := s.jobs.RetryJob(id, true)
		if err != nil {
			if e := s.jobErr(err, "only a completed or failed job can be retried; use get_job to see its state"); e != nil {
				return nil, jobActionOut{}, e
			}
			return nil, jobActionOut{}, s.internal("retry failed", err)
		}
		if n == 0 {
			return nil, jobActionOut{}, userErrf("the job has no failed emails, there is nothing to retry")
		}
		out := s.jobAction(ctx, auth, "retry", id, n, from, foreignDetails(foreign))
		out.Note = "The failed emails are pending again and the job is running: the worker sends them now. Follow it with get_job."
		return nil, out, nil
	})
}

func (s *Server) addSendABWinner(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "send_ab_winner",
		Description: "Send a chosen template version to the FINAL PART of the A/B test of a running or paused job: the recipients that wait for the winner get it now (on a paused job: after resume_job), REAL MAIL that cannot be recalled. " + anyJob +
			"The version must be one of the test (variant_id from the ab results of get_job); the winner can be sent once. " +
			"Call get_job first and show the results of the versions and delivery.held, the number of people who get the winner. " + foreignJob + consentRule,
		Annotations: destructive("Send A/B winner"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in sendWinnerIn) (*sdk.CallToolResult, jobActionOut, error) {
		id := strings.TrimSpace(in.JobID)
		variant := strings.TrimSpace(in.VariantID)
		if id == "" {
			return nil, jobActionOut{}, errors.New("job_id is required (see list_jobs)")
		}
		if variant == "" {
			return nil, jobActionOut{}, errors.New("variant_id is required (see the ab results of get_job)")
		}
		foreign, err := s.confirmForeignJob(auth, "send_ab_winner", id, in.ConfirmCode, []string{"running", "paused"},
			func(job *models.SendJob, st models.JobStats) (string, any, error) {
				if !job.AB.Enabled() || st.Held == 0 {
					return "", nil, nil
				}
				return fmt.Sprintf("The chosen version goes to %d recipient(s), and the choice cannot be changed.", st.Held), []any{variant, st.Held}, nil
			})
		if err != nil {
			return nil, jobActionOut{}, err
		}
		res, err := repository.PickABWinner(s.jobs, s.tracking, id, variant)
		if err != nil {
			switch {
			case errors.Is(err, repository.ErrNoABTest):
				return nil, jobActionOut{}, userErrf("the job has no A/B test")
			case errors.Is(err, repository.ErrNotInABTest):
				return nil, jobActionOut{}, userErrf("variant_id is not one of the versions of the A/B test (see the ab results of get_job)")
			case errors.Is(err, repository.ErrABDecided):
				return nil, jobActionOut{}, userErrf("the winner has already been sent")
			}
			if e := s.jobErr(err, "the winner can be sent only while the job is running or paused; use get_job to see its state"); e != nil {
				return nil, jobActionOut{}, e
			}
			return nil, jobActionOut{}, s.internal("send A/B winner", err)
		}
		details := map[string]any{"variant": res.VariantName, "variant_id": variant, "recipients": res.Released}
		maps.Copy(details, foreignDetails(foreign))
		out := s.jobAction(ctx, auth, "ab_winner", id, res.Released, res.Job.Status, details)
		if out.Status == "paused" {
			out.Note = fmt.Sprintf("Version %s is set for the %d recipients of the final part, but the job is PAUSED: they get it after resume_job.", capName(res.VariantName), res.Released)
		} else {
			out.Note = fmt.Sprintf("Version %s goes to the %d recipients of the final part now. Follow it with get_job.", capName(res.VariantName), res.Released)
		}
		return nil, out, nil
	})
}

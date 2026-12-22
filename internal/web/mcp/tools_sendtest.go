package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
	emailtpl "github.com/foxzi/sendry/internal/web/template"
)

// The group that sends mail. The limits are deliberately tight: a token must
// not be a mail cannon, whatever an assistant is told to do.
const (
	// MaxTestRecipients is how many addresses one send_test_email call may carry.
	MaxTestRecipients = 5
	// MaxPilotRecipients caps a pilot launched through MCP; the panel itself
	// allows 100.
	MaxPilotRecipients     = 10
	defaultPilotRecipients = 5
	// PilotWindow is the time PilotsPerHour counts in, and the time a list
	// rests after a pilot (from the panel or MCP) before the next one.
	PilotWindow       = time.Hour
	testSubjectPrefix = "[TEST] "
	pilotStrategy     = "round-robin"
)

func (s *Server) sendTestTools() []tool {
	return []tool{
		{name: "send_test_email", perm: models.MCPPermSendTest, add: s.addSendTestEmail},
		{name: "launch_pilot", perm: models.MCPPermSendTest, add: s.addLaunchPilot},
	}
}

// waitText says how long to wait, for a refused call.
func waitText(d time.Duration) string {
	m := int(d.Minutes()) + 1
	return strconv.Itoa(m) + " min"
}

// refused logs a call the rules turned down, without addresses, and returns
// the error to answer with.
func (s *Server) refused(auth *models.MCPAuth, tool, reason string, err error) error {
	s.logger.Warn("MCP: call refused", "tool", tool, "reason", reason, "token_id", auth.Token.ID, "user_id", auth.User.ID)
	return err
}

// mtaNames lists the configured MTA servers.
func (s *Server) mtaNames() []string {
	if s.sendry == nil {
		return nil
	}
	var out []string
	for _, srv := range s.sendry.GetServers() {
		out = append(out, srv.Name)
	}
	return out
}

// ---- send_test_email

type sendTestIn struct {
	CampaignID string   `json:"campaign_id" jsonschema:"campaign to test, from list_campaigns; its sender, Reply-To, variables and the chosen template version are used"`
	Variant    string   `json:"variant,omitempty" jsonschema:"version to send, A or B; A by default"`
	To         []string `json:"to,omitempty" jsonschema:"addresses to send to, at most 5; your own address by default. Only your own address is accepted, and with the right to see recipient addresses also the addresses of panel users"`
	Server     string   `json:"server,omitempty" jsonschema:"MTA server name; the first configured one by default"`
}

type testResultOut struct {
	To        string `json:"to"`
	Status    string `json:"status" jsonschema:"queued (accepted by the MTA) or failed"`
	MessageID string `json:"message_id,omitempty"`
	Error     string `json:"error,omitempty"`
}

type sendTestOut struct {
	CampaignID string          `json:"campaign_id"`
	Variant    string          `json:"variant"`
	Server     string          `json:"server"`
	From       string          `json:"from"`
	Subject    string          `json:"subject"`
	Queued     int             `json:"queued"`
	Failed     int             `json:"failed"`
	Results    []testResultOut `json:"results"`
	Note       string          `json:"note,omitempty"`
}

// allowedTestRecipients is the set of addresses a token may send a test to:
// its owner, and with the right to see addresses the other panel users. The
// right matters because accepting an address would otherwise tell whether it
// belongs to a user.
func (s *Server) allowedTestRecipients(auth *models.MCPAuth) (map[string]bool, error) {
	allowed := map[string]bool{repository.NormalizeEmail(auth.User.Email): true}
	if auth.Can(models.MCPPermPII) {
		users, err := s.settings.ListUsers()
		if err != nil {
			return nil, s.internal("list users", err)
		}
		for _, u := range users {
			allowed[repository.NormalizeEmail(u.Email)] = true
		}
	}
	return allowed, nil
}

// checkTestRecipients returns the normalised, unique addresses of a call; the
// owner's own when none is given.
func (s *Server) checkTestRecipients(auth *models.MCPAuth, in []string) ([]string, error) {
	if len(in) == 0 {
		own := repository.NormalizeEmail(auth.User.Email)
		if repository.ValidateEmail(own) != "" {
			return nil, s.refused(auth, "send_test_email", "owner address invalid",
				userErrf("the email address of your panel account is not a valid address, so there is nowhere to send the test; fix it in the panel"))
		}
		return []string{own}, nil
	}
	if len(in) > MaxTestRecipients {
		return nil, userErrf("to: at most %d addresses per call", MaxTestRecipients)
	}
	allowed, err := s.allowedTestRecipients(auth)
	if err != nil {
		return nil, err
	}
	var out []string
	seen := map[string]bool{}
	for _, a := range in {
		a = repository.NormalizeEmail(a)
		if msg := repository.ValidateEmail(a); msg != "" {
			shown, _ := capText(a, 80)
			return nil, userErrf("to: %q is not a valid address: %s", shown, msg)
		}
		if !allowed[a] {
			who := "your own address"
			if auth.Can(models.MCPPermPII) {
				who = "your own address or the address of a panel user"
			}
			return nil, s.refused(auth, "send_test_email", "address not allowed",
				userErrf("to: test emails go only to %s; the address given is not allowed", who))
		}
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return out, nil
}

// testMail is one rendered test email.
type testMail struct {
	to  string
	req *sendry.SendRequest
}

func (s *Server) addSendTestEmail(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "send_test_email",
		Description: "Send a test email of a campaign: the template version A (or B) rendered with the campaign's variables and sample values for the rest, " +
			"from the campaign's sender with its Reply-To, through an MTA server, as the panel's test send does. The subject starts with [TEST], links are not tracked, " +
			"and the email shows in list_sends as a test. " +
			"Recipients are restricted: with no `to` it goes to YOUR OWN address (the owner of this token); `to` may hold up to 5 addresses, and only your own address is accepted, " +
			"or, if the token has the right to see recipient addresses, also addresses of panel users. Any other address is refused. " +
			"A token may send at most 20 test emails an hour. This sends real mail but never to recipient lists: use launch_pilot for that.",
		Annotations: &sdk.ToolAnnotations{Title: "Send test email", DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in sendTestIn) (*sdk.CallToolResult, sendTestOut, error) {
		names := s.mtaNames()
		if len(names) == 0 {
			return nil, sendTestOut{}, userErrf("no MTA server is configured, nothing can be sent")
		}
		serverName := strings.TrimSpace(in.Server)
		if serverName == "" {
			serverName = names[0]
		}
		client, err := s.sendry.GetClient(serverName)
		if err != nil {
			shown, _ := capText(serverName, 60)
			return nil, sendTestOut{}, userErrf("server %q not found; configured: %s", shown, strings.Join(names, ", "))
		}
		to, err := s.checkTestRecipients(auth, in.To)
		if err != nil {
			return nil, sendTestOut{}, err
		}
		c, err := s.findCampaign(in.CampaignID)
		if err != nil {
			return nil, sendTestOut{}, err
		}
		if err := checkFromEmail(c.FromEmail); err != nil {
			return nil, sendTestOut{}, fmt.Errorf("the campaign has no usable sender (%w); fix it with update_campaign", err)
		}
		variants, err := s.campaigns.GetVariants(c.ID)
		if err != nil {
			return nil, sendTestOut{}, s.internal("campaign variants", err)
		}
		variants = repository.ActiveVariants(variants)
		if len(variants) == 0 {
			return nil, sendTestOut{}, userErrf("the campaign has no template version; add one with set_campaign_variants")
		}
		name := strings.ToUpper(strings.TrimSpace(in.Variant))
		if name == "" {
			name = "A"
		}
		var variant *models.CampaignVariant
		for i := range variants {
			if variants[i].Name == name {
				variant = &variants[i]
			}
		}
		if variant == nil {
			return nil, sendTestOut{}, userErrf("the campaign has no active version %q (see get_campaign)", name)
		}
		t, err := s.templates.GetByID(variant.TemplateID)
		if err != nil {
			return nil, sendTestOut{}, s.internal("get template", err)
		}
		if t == nil {
			return nil, sendTestOut{}, userErrf("the template of version %s no longer exists", name)
		}

		subjectSrc := t.Subject
		if v := strings.TrimSpace(variant.SubjectOverride); v != "" {
			subjectSrc = v
		}
		// Parsing comes first, so a hostile or broken template is rejected
		// before the non-linear sample builder runs.
		if err := emailtpl.Analyzable(t.HTML, t.Text, t.Preheader, subjectSrc); err != nil {
			return nil, sendTestOut{}, fmt.Errorf("the template is too complex to send: %w", err)
		}
		campaignVars := map[string]any{}
		if strings.TrimSpace(c.Variables) != "" {
			if err := json.Unmarshal([]byte(c.Variables), &campaignVars); err != nil {
				return nil, sendTestOut{}, userErrf("the campaign variables are not valid JSON; set them again with update_campaign")
			}
		}
		globals, err := s.settings.GetGlobalVariablesMap()
		if err != nil {
			s.logger.Error("MCP: global variables failed", "error", err)
		}
		from := c.FromEmail
		if c.FromName != "" {
			from = c.FromName + " <" + c.FromEmail + ">"
		}
		var mails []testMail
		var subject string
		for _, addr := range to {
			// the same data the panel's campaign test renders with
			data := emailtpl.CampaignTestData(t.HTML+" "+t.Text+" "+subjectSrc+" "+t.Preheader, globals, campaignVars)
			data["email"] = addr
			data["recipient_email"] = addr
			sub, html, text, err := emailtpl.RenderParts(subjectSrc, t.Preheader, t.HTML, t.Text, data)
			if err != nil {
				return nil, sendTestOut{}, fmt.Errorf("the template does not render: %w", err)
			}
			subject = testSubjectPrefix + sub
			req := &sendry.SendRequest{
				From: from, To: []string{addr}, Subject: subject, HTML: emailtpl.AbsoluteURLs(html, s.publicURL, s.uploadURL), Body: text,
			}
			if rt := strings.TrimSpace(c.ReplyTo); rt != "" {
				req.Headers = map[string]string{"Reply-To": rt}
			}
			mails = append(mails, testMail{addr, req})
		}

		if ok, wait := s.testQuota.take(auth.User.ID, len(mails)); !ok {
			return nil, sendTestOut{}, s.refused(auth, "send_test_email", "test quota", userErrf("test email limit reached (%d an hour per token); try again in about %s", TestEmailsPerHour, waitText(wait)))
		}

		ip, _ := ctx.Value(ipKey{}).(string)
		out := sendTestOut{CampaignID: c.ID, Variant: variant.Name, Server: serverName, From: from, Subject: subject, Results: []testResultOut{}}
		for _, m := range mails {
			res := testResultOut{To: m.to}
			// recorded as a test send, like the panel's: it counts in the
			// statistics and the worker follows its delivery on the MTA
			rec := s.recordTestSend(m.req, t.ID, serverName, ip)
			resp, err := client.Send(ctx, m.req)
			if err != nil {
				s.logger.Error("MCP: test email failed", "server", serverName, "campaign_id", c.ID, "error", err)
				res.Status, res.Error = models.SendStatusFailed, "the MTA server did not accept the email (details are in the panel log)"
				out.Failed++
				if rec != nil {
					s.updateSend(rec.ID, models.SendStatusFailed, err.Error(), "")
				}
			} else {
				res.Status, res.MessageID = models.SendStatusQueued, resp.ID
				out.Queued++
				if rec != nil {
					s.updateSend(rec.ID, models.SendStatusQueued, "", resp.ID)
				}
			}
			out.Results = append(out.Results, res)
		}
		s.auditEntity(ctx, auth, "campaign", "test_send", c.ID, map[string]any{
			"variant": variant.Name, "server": serverName, "to": to, "recipients": len(mails), "queued": out.Queued, "failed": out.Failed,
		})
		out.Note = "Test emails are queued on the MTA; delivery shows in list_sends (kind test)."
		return nil, out, nil
	})
}

// recordTestSend writes the pending test send record, as the panel's test
// send does. A failure to record does not stop the email.
func (s *Server) recordTestSend(req *sendry.SendRequest, templateID, serverName, ip string) *models.Send {
	send, err := s.sends.RecordTest(req.From, req.To, req.Subject, templateID, serverName, ip)
	if err != nil {
		s.logger.Error("MCP: failed to record test send", "error", err)
		return nil
	}
	return send
}

func (s *Server) updateSend(id, status, errorMsg, serverMsgID string) {
	if err := s.sends.UpdateStatus(id, status, errorMsg, serverMsgID, nil); err != nil {
		s.logger.Error("MCP: failed to update test send status", "send_id", id, "error", err)
	}
}

// ---- launch_pilot

type launchPilotIn struct {
	CampaignID string   `json:"campaign_id" jsonschema:"campaign to send, from list_campaigns; it needs at least one template version"`
	ListID     string   `json:"list_id" jsonschema:"recipient list prepared in the panel by a person, from list_recipient_lists (a list you created or changed through MCP has pilot_allowed=false until a person presses \"Mark as reviewed\" on its page); the pilot goes to its first active recipients"`
	Limit      int      `json:"limit,omitempty" jsonschema:"how many recipients, 5 by default, at most 10"`
	Servers    []string `json:"servers,omitempty" jsonschema:"MTA servers to send through; all configured ones by default"`
}

type launchPilotOut struct {
	JobID               string   `json:"job_id" jsonschema:"follow it with get_job"`
	Status              string   `json:"status"`
	Recipients          int      `json:"recipients" jsonschema:"how many real recipients get the email; fewer than limit when the list has fewer active recipients"`
	SkippedUnsubscribed int      `json:"skipped_unsubscribed,omitempty"`
	Versions            int      `json:"versions" jsonschema:"template versions in use; with two they are split evenly"`
	Servers             []string `json:"servers"`
	Note                string   `json:"note"`
}

// pilotRefusal turns a refused launch into the answer to the caller.
func (s *Server) pilotRefusal(auth *models.MCPAuth, ref *repository.LaunchRefused) error {
	switch ref.Reason {
	case repository.LaunchUnfinished:
		return s.refused(auth, "launch_pilot", "launch unfinished", userErrf("the campaign already has a launch that is %s (job %s); wait until it finishes or cancel it in the panel", ref.Status, ref.JobID))
	case repository.LaunchListFromMCP:
		return s.refused(auth, "launch_pilot", "list from MCP", userErrf("a pilot sends real mail, so it needs a recipient list prepared in the panel by a person: this list was created or changed through MCP and is not accepted until a person has checked it. Ask a person to open the list page in the panel and press \"Mark as reviewed\" (or to prepare another list there); you cannot do this yourself, and a later change of the list through MCP needs a new review"))
	case repository.LaunchListRecentPilot:
		return s.refused(auth, "launch_pilot", "list rested", userErrf("this list already had a pilot within the last %d hour(s) (from the panel or MCP), and a repeat would send to the same people; try again in about %s", int(PilotWindow.Hours()), waitText(ref.RetryAfter)))
	case repository.LaunchPilotQuota:
		return s.refused(auth, "launch_pilot", "pilot quota", userErrf("pilot limit reached (%d an hour per user); try again in about %s", PilotsPerHour, waitText(ref.RetryAfter)))
	}
	return s.internal("launch pilot", ref)
}

func (s *Server) addLaunchPilot(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "launch_pilot",
		Description: "Launch a PILOT of a campaign: the real email, from the campaign's sender, goes to the first active recipients of a recipient list right away " +
			"(5 by default, at most 10; the panel's own limit is 100). It is the same pilot as the launch page's: the first recipients of the list in the panel's order (most recently added first), " +
			"unsubscribed, bounced, complained and blocked addresses are never sent to, the A/B test does not apply (two versions are split evenly), and the run is marked as a pilot (dry run) in list_jobs. " +
			"THESE ARE REAL EMAILS TO REAL PEOPLE and cannot be undone once the worker picks them up. " +
			"Limits: the list must be one prepared in the panel by a person: a list that was ever created or changed through MCP (create_recipient_list, add_recipients, import_recipients_csv, by any token) is refused. " +
			"It starts at once (no scheduling). One launch per campaign at a time (refused while another launch of the campaign is scheduled, running or paused). " +
			"A list that had a pilot, from the panel or MCP, within the last hour is refused. At most 3 pilots an hour per user, across all of the user's tokens. " +
			"A full launch is a separate step: preview_launch and launch_campaign of the launch group (the person must agree to it), or the panel. Pilot statistics show in get_job. " +
			"Side effect: the panel's full-launch form pre-fills the recipient list from the latest pilot.",
		Annotations: &sdk.ToolAnnotations{Title: "Launch pilot", DestructiveHint: ptr(false), OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in launchPilotIn) (*sdk.CallToolResult, launchPilotOut, error) {
		limit := in.Limit
		if limit < 0 || limit > MaxPilotRecipients {
			return nil, launchPilotOut{}, userErrf("limit: a pilot sends to 1 to %d recipients", MaxPilotRecipients)
		}
		if limit == 0 {
			limit = defaultPilotRecipients
		}
		names := s.mtaNames()
		if len(names) == 0 {
			return nil, launchPilotOut{}, userErrf("no MTA server is configured, nothing can be sent")
		}
		servers := names
		if len(in.Servers) > 0 {
			servers = nil
			for _, n := range in.Servers {
				n = strings.TrimSpace(n)
				if !slices.Contains(names, n) {
					shown, _ := capText(n, 60)
					return nil, launchPilotOut{}, userErrf("server %q not found; configured: %s", shown, strings.Join(names, ", "))
				}
				if !slices.Contains(servers, n) {
					servers = append(servers, n)
				}
			}
		}
		c, err := s.findCampaign(in.CampaignID)
		if err != nil {
			return nil, launchPilotOut{}, err
		}
		if err := checkFromEmail(c.FromEmail); err != nil {
			return nil, launchPilotOut{}, userErrf("the campaign has no usable sender (%s); fix it with update_campaign", err)
		}
		variants, err := s.campaigns.GetVariants(c.ID)
		if err != nil {
			return nil, launchPilotOut{}, s.internal("campaign variants", err)
		}
		variants = repository.ActiveVariants(variants)
		if len(variants) == 0 {
			return nil, launchPilotOut{}, userErrf("the campaign has no template version; add one with set_campaign_variants")
		}
		list, err := s.findList(in.ListID)
		if err != nil {
			return nil, launchPilotOut{}, err
		}
		recipients, unsubscribed, err := s.recipient.JobRecipients(list.ID, nil, limit)
		if err != nil {
			return nil, launchPilotOut{}, s.internal("get recipients", err)
		}
		if len(recipients) == 0 {
			return nil, launchPilotOut{}, userErrf("the recipient list has no active recipients")
		}

		serversJSON, _ := json.Marshal(servers)
		job := &models.SendJob{
			CampaignID: c.ID, RecipientListID: list.ID, Servers: string(serversJSON), Strategy: pilotStrategy,
			DryRun: true, DryRunLimit: limit, MCPUserID: auth.User.ID,
			TrackOpens: c.TrackOpens && s.hasPublicOrigin(), // no pixel without the public origin
		}
		// versions and servers in rotation, the unsubscribed passed over as
		// skipped items: the panel's own item builder
		items := repository.BuildJobItems(recipients, unsubscribed, repository.JobItemPlan{
			Variants: variants, Servers: servers,
			NextServer: repository.RotateIndex(len(servers)), NextVariant: repository.RotateIndex(len(variants)),
		})
		// The rules are checked in the transaction that stores the job, so two
		// calls at once cannot both pass; a refusal or a failure stores
		// nothing and spends no quota (the pilot limit counts stored jobs).
		err = s.jobs.LaunchJob(job, items, len(unsubscribed), &repository.LaunchGuard{
			OneAtATime: true, ListNotFromMCP: true,
			PilotListCooldown: PilotWindow, MCPPilotsPerUser: PilotsPerHour, MCPPilotWindow: PilotWindow,
		})
		if err != nil {
			var ref *repository.LaunchRefused
			if errors.As(err, &ref) {
				return nil, launchPilotOut{}, s.pilotRefusal(auth, ref)
			}
			return nil, launchPilotOut{}, s.txError("launch pilot", err)
		}
		s.auditEntity(ctx, auth, "campaign", "send", c.ID, map[string]any{
			"job_id": job.ID, "recipients": len(recipients), "pilot": true, "list_id": list.ID, "servers": servers,
		})
		return nil, launchPilotOut{
			JobID: job.ID, Status: job.Status, Recipients: len(recipients), SkippedUnsubscribed: len(unsubscribed),
			Versions: len(variants), Servers: servers,
			Note: "The pilot is running: the worker sends the emails now. Follow it with get_job.",
		}, nil
	})
}

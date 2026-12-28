package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// Some calls touch what another person set going. Such a call is refused the
// first time with a warning and a code; the same call with the code goes
// through. The code belongs to what the warning said, so when that changes the
// warning is given again. It works once and only for the token that got it: one
// yes of the person is one action.

// confirmTTL is how long the person may think about a warning.
const confirmTTL = time.Hour

type issuedCode struct {
	code    string
	expires time.Time
}

// confirmCodes keeps the codes in memory, by token and state: after a restart
// the warning is given again.
type confirmCodes struct {
	mu sync.Mutex
	m  map[string]issuedCode
}

// use reports whether code was issued for the key, and removes it then.
// Otherwise it returns the code to show; a repeated call gets the same one, so
// codes cannot be collected for several actions.
func (c *confirmCodes) use(key, code string) (ok bool, issued string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, v := range c.m {
		if !now.Before(v.expires) {
			delete(c.m, k)
		}
	}
	e, known := c.m[key]
	if known && code == e.code {
		delete(c.m, key)
		return true, ""
	}
	if !known {
		raw := make([]byte, 6)
		_, _ = rand.Read(raw) // never fails
		e.code = hex.EncodeToString(raw)
	}
	e.expires = now.Add(confirmTTL)
	c.m[key] = e
	return false, e.code
}

// confirm checks the code of a call against what the call would do now. When
// it is not confirmed, the returned code goes into the warning.
func (s *Server) confirm(auth *models.MCPAuth, code string, state ...any) (ok bool, issued string) {
	return s.codes.use(auth.Token.ID+" "+stateDigest(state...), strings.TrimSpace(code))
}

// foreignJob is the rule of the tools that act on a job.
const foreignJob = "A job that the owner of this token did not launch is refused first, with a WARNING whose launch it is and a confirm_code: show the warning to the person and repeat the call with the code only after their explicit yes. "

// stateDigest is a short digest of what a warning or a preview showed.
func stateDigest(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:6])
}

// launchedBy tells whether the job was launched by the owner of the token, and
// describes who did it otherwise. The address of another user is shown only
// with the right to see addresses.
func (s *Server) launchedBy(auth *models.MCPAuth, job *models.SendJob) (own bool, who string, err error) {
	id, email, where := job.MCPUserID, "", "through MCP"
	if id != "" {
		u, err := s.settings.GetUserByID(id)
		if err != nil {
			return false, "", s.internal("launch owner", err)
		}
		if u != nil {
			email = u.Email
		}
	} else {
		where = "in the panel"
		if id, email, err = s.settings.JobLauncher(job.CampaignID, job.ID); err != nil {
			return false, "", s.internal("launch owner", err)
		}
	}
	switch {
	case id == auth.User.ID:
		return true, "", nil
	case id == "":
		return false, "an unknown user " + where, nil
	case email != "" && auth.Can(models.MCPPermPII):
		return false, cleanText(email, 200) + " " + where, nil
	}
	return false, "another panel user " + where, nil
}

// confirmForeignJob refuses an action on a job somebody else launched until
// the call carries the code of the warning. from are the statuses the action
// works from: in another one, as with a missing job, the action itself gives
// the reason. effect describes the consequence; state is what it depends on.
// foreign is true for a confirmed action on such a job.
func (s *Server) confirmForeignJob(auth *models.MCPAuth, tool, id, code string, from []string,
	effect func(*models.SendJob, models.JobStats) (text string, state any, err error)) (foreign bool, err error) {
	job, err := s.jobs.GetByID(id)
	if err != nil {
		return false, s.internal("find job", err)
	}
	if job == nil || !slices.Contains(from, job.Status) {
		return false, nil
	}
	own, who, err := s.launchedBy(auth, job)
	if err != nil || own {
		return false, err
	}
	st, err := s.jobs.GetStats(id)
	if err != nil {
		return false, s.internal("job stats", err)
	}
	text, state, err := effect(job, st)
	if err != nil {
		return false, err
	}
	if text == "" { // nothing to do, the action says so
		return false, nil
	}
	ok, issued := s.confirm(auth, code, tool, id, job.Status, who, state)
	if ok {
		return true, nil
	}
	return false, s.refused(auth, tool, "launch of another user", userErrf(
		"WARNING: this is NOT a launch of your user. Job %s (campaign %q, list %q, %s) was launched by %s. %s Nothing was changed. "+
			"Show this warning to the person, and only after their explicit yes repeat the call with confirm_code %q",
		job.ID, capName(job.CampaignName), capName(job.ListName), job.Status, who, text, issued))
}

// foreignDetails marks a confirmed action on another user's launch in the audit log.
func foreignDetails(foreign bool) map[string]any {
	if !foreign {
		return nil
	}
	return map[string]any{"foreign_launch": true}
}

// scheduledList names the launches of a warning.
func scheduledList(jobs []repository.UnfinishedJob) string {
	var out []string
	for i, j := range jobs {
		if i == 5 {
			out = append(out, fmt.Sprintf("and %d more", len(jobs)-i))
			break
		}
		at := "time not set"
		if j.ScheduledAt != nil {
			at = "starts " + j.ScheduledAt.Format("2006-01-02 15:04 MST")
		}
		out = append(out, fmt.Sprintf("job %s (campaign %q, %s)", j.ID, capName(j.Campaign), at))
	}
	return strings.Join(out, ", ")
}

// confirmScheduled refuses a change that reaches launches scheduled in the
// panel until the call carries the code of the warning. what names the change,
// state is its content.
func (s *Server) confirmScheduled(auth *models.MCPAuth, tool, code, what string, jobs []repository.UnfinishedJob, state any) error {
	if len(jobs) == 0 {
		return nil
	}
	ok, issued := s.confirm(auth, code, tool, jobs, state)
	if ok {
		return nil
	}
	return userErrf("WARNING: there is a scheduled launch that has not started yet: %s. It takes its settings when it starts, so this change (%s) WILL CHANGE THE EMAIL IT SENDS. Nothing was saved. "+
		"Show this warning to the person, and only after their explicit yes repeat the call with confirm_code %q", scheduledList(jobs), what, issued)
}

// confirmContent refuses a change of what a template looks like until the call
// carries the code of the warning, when the next emails are sent with it: by a
// site through the API or by a launch scheduled in the panel.
func (s *Server) confirmContent(auth *models.MCPAuth, tool, code, what string, old, t *models.Template) error {
	jobs, err := s.campaigns.ScheduledWithTemplate(t.ID)
	if err != nil {
		return s.internal("scheduled launches of a template", err)
	}
	live, err := s.sends.TemplateSentByAPI(t.ID)
	if err != nil {
		return s.internal("sends of a template", err)
	}
	state := []any{t.ID, old.CurrentVersion, t.Subject, t.Preheader, t.HTML, t.Text}
	if !live {
		return s.confirmScheduled(auth, tool, code, what, jobs, state)
	}
	ok, issued := s.confirm(auth, code, tool, "live", jobs, state)
	if ok {
		return nil
	}
	also := ""
	if len(jobs) > 0 {
		also = " It is also used by a launch that has not started yet: " + scheduledList(jobs) + "."
	}
	return userErrf("WARNING: template %q is IN USE: a site sends it through the API, and this change (%s) reaches the next emails to real people at once.%s Nothing was saved. "+
		"Show this warning and the change to the person, and only after their explicit yes repeat the call with confirm_code %q", capName(old.Name), what, also, issued)
}

// liveFields lists the changed campaign fields that a launch scheduled in the
// panel reads when it starts. The name is one while UTM tags are on.
func liveFields(old, c *models.Campaign) []string {
	var out []string
	for _, f := range []struct {
		name    string
		changed bool
	}{
		{"sender address", old.FromEmail != c.FromEmail},
		{"sender name", old.FromName != c.FromName},
		{"Reply-To", old.ReplyTo != c.ReplyTo},
		{"variables", !sameVariables(old.Variables, c.Variables)},
		{"open tracking", old.TrackOpens != c.TrackOpens},
		{"click tracking", old.TrackClicks != c.TrackClicks},
		{"UTM tags", old.AddUTM != c.AddUTM},
		{"campaign name in the UTM tags", c.AddUTM && old.Name != c.Name},
	} {
		if f.changed {
			out = append(out, f.name)
		}
	}
	return out
}

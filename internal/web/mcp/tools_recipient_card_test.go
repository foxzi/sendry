package mcp

import (
	"slices"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

func TestRecipientCardToolRights(t *testing.T) {
	s := &Server{}
	for key, want := range map[string][]string{
		models.MCPPermRecipView:   {"get_recipient", "list_recipients"},
		models.MCPPermRecipRemove: {"remove_recipients", "unsubscribe_recipients"},
	} {
		got := s.ToolNames([]string{key})
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v", key, got)
		}
	}
	for _, n := range s.ToolNames([]string{models.MCPPermRead, models.MCPPermPII, models.MCPPermRecip, models.MCPPermDeleteLists}) {
		if slices.Contains([]string{"get_recipient", "list_recipients", "remove_recipients", "unsubscribe_recipients"}, n) {
			t.Errorf("%s exposed without its right", n)
		}
	}
}

func TestUpdateRecipient(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip, models.MCPPermRecipView).Token)
	list := newList(t, cs, "L")
	addRecips(t, cs, list, false, map[string]any{"email": "a@example.com", "name": "Ann", "variables": map[string]any{"city": "Berlin", "old": "x"}})
	if _, err := d.Exec(`UPDATE recipients SET tags = '["vip","old"]', variables = '{"id":12345678901234567890,"city":"Berlin","old":"x"}'`); err != nil {
		t.Fatal(err)
	}
	rr := repository.NewRecipientRepository(d)
	review := func() {
		t.Helper()
		l, _ := rr.GetListByID(list)
		if err := rr.MarkReviewed(list, "p@example.org", repository.ReviewToken(l)); err != nil {
			t.Fatal(err)
		}
	}
	review()

	edit := map[string]any{"list_id": list, "email": " A@Example.com ", "name": "", "set_variables": map[string]any{"dept": "R&D"},
		"remove_variables": []string{"old"}, "add_tags": []string{"new", "vip"}, "remove_tags": []string{"old"}}
	var out updateRecipientOut
	decode(t, call(t, cs, "update_recipient", edit), &out)
	if !slices.Equal(out.Changed, []string{"name", "variables", "tags"}) || !slices.Equal(out.Tags, []string{"vip", "new"}) ||
		!slices.Equal(out.VariableNames, []string{"city", "dept", "id"}) {
		t.Errorf("out: %+v", out)
	}
	rec, _ := rr.GetRecipientByEmail(list, "a@example.com")
	if rec.Name != "" || rec.Tags != `["vip","new"]` || rec.Variables != `{"city":"Berlin","dept":"R&D","id":12345678901234567890}` {
		t.Errorf("stored: %+v", rec)
	}
	if need, _ := rr.NeedsReview(list); !need {
		t.Error("an edit must need a review")
	}

	// the same edit again changes nothing and asks for no review
	review()
	decode(t, call(t, cs, "update_recipient", edit), &out)
	if need, _ := rr.NeedsReview(list); len(out.Changed) != 0 || need {
		t.Errorf("repeat: %+v need=%v", out, need)
	}

	// the status is never touched
	if _, err := d.Exec(`UPDATE recipients SET status = 'bounced'`); err != nil {
		t.Fatal(err)
	}
	decode(t, call(t, cs, "update_recipient", map[string]any{"list_id": list, "email": "a@example.com", "name": "B"}), &out)
	if out.Status != "bounced" || dbStatus(t, d, list, "a@example.com") != "bounced" {
		t.Errorf("status: %+v", out)
	}

	// without the right to see recipients the answer does not describe the card
	blind := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	if raw := call(t, blind, "update_recipient", map[string]any{"list_id": list, "email": "a@example.com", "name": "B"}); strings.Contains(raw, "bounced") || strings.Contains(raw, "vip") || strings.Contains(raw, "city") {
		t.Errorf("card shown without the right: %s", raw)
	}

	many := make([]string, 31)
	for i := range many {
		many[i] = strings.Repeat("t", i+1)
	}
	for name, in := range map[string]map[string]any{
		"nothing":   {},
		"bad name":  {"name": strings.Repeat("x", 201)},
		"bad var":   {"set_variables": map[string]any{"1x": "v"}},
		"comma tag": {"add_tags": []string{"a,b"}},
		"many tags": {"add_tags": many},
		"not there": {"email": "no@example.com", "name": "x"},
	} {
		in["list_id"] = list
		if in["email"] == nil {
			in["email"] = "a@example.com"
		}
		if msg := callErr(t, cs, "update_recipient", in); strings.Contains(msg, "failed") {
			t.Errorf("%s: %s", name, msg)
		}
	}
	var n int
	for _, a := range auditRows(t, d) {
		if a.Action == "recipient_update" && a.EntityID == list {
			n++
		}
	}
	if n != 2 {
		t.Errorf("audit rows: %d", n)
	}
}

func TestUpdateRecipientList(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip, models.MCPPermDeleteLists).Token)
	list := newList(t, cs, "Old")
	call(t, cs, "update_recipient_list", map[string]any{"list_id": list, "name": " New ", "description": "about"})
	call(t, cs, "update_recipient_list", map[string]any{"list_id": list, "description": ""})
	l, _ := repository.NewRecipientRepository(d).GetListByID(list)
	if l.Name != "New" || l.Description != "" {
		t.Errorf("list: %+v", l)
	}
	callErr(t, cs, "update_recipient_list", map[string]any{"list_id": list})
	callErr(t, cs, "update_recipient_list", map[string]any{"list_id": list, "name": " "})
	// its own change does not make the list look changed in the panel
	if p := previewDelete(t, cs, "recipient_list", list); !p.CanDelete {
		t.Errorf("blockers: %v", p.Blockers)
	}
}

func TestListAndGetRecipient(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip, models.MCPPermRecipView, models.MCPPermRecipRemove).Token)
	one, two := newList(t, cs, "One"), newList(t, cs, "Two")
	addRecips(t, cs, one, false, map[string]any{"email": "ann@example.com", "name": "Ann", "variables": map[string]any{"city": "Berlin"}}, rec("bob@example.com"), rec("cid@example.org"))
	addRecips(t, cs, two, false, rec("ann@example.com"))
	call(t, cs, "update_recipient", map[string]any{"list_id": one, "email": "bob@example.com", "add_tags": []string{"vip"}})
	call(t, cs, "unsubscribe_recipients", map[string]any{"list_id": one, "emails": []string{"ann@example.com"}})

	list := func(in map[string]any) listRecipientsOut {
		t.Helper()
		var out listRecipientsOut
		decode(t, call(t, cs, "list_recipients", in), &out)
		return out
	}
	seen := map[string]bool{}
	for off := 0; off < 3; off++ { // rows of one call share the time: paging must still be stable
		out := list(map[string]any{"list_id": one, "limit": 1, "offset": off})
		if out.Total != 3 || out.HasMore != (off < 2) || len(out.Recipients) != 1 {
			t.Fatalf("page %d: %+v", off, out)
		}
		seen[out.Recipients[0].Email] = true
	}
	if len(seen) != 3 {
		t.Errorf("pages: %v", seen)
	}
	if out := list(map[string]any{"list_id": one, "tag": "vip"}); out.Total != 1 || out.Recipients[0].Email != "bob@example.com" || !slices.Equal(out.Recipients[0].Tags, []string{"vip"}) {
		t.Errorf("tag: %+v", out)
	}
	if out := list(map[string]any{"list_id": one, "status": "unsubscribed"}); out.Total != 1 {
		t.Errorf("status: %+v", out)
	}
	if out := list(map[string]any{"search": "ann@"}); len(out.Recipients) != 2 || out.HasMore {
		t.Errorf("all lists: %+v", out)
	}
	if out := list(map[string]any{"search": "example", "limit": 2}); len(out.Recipients) != 2 || !out.HasMore {
		t.Errorf("all lists, more: %+v", out)
	}
	callErr(t, cs, "list_recipients", map[string]any{"search": "an"})
	callErr(t, cs, "list_recipients", map[string]any{"list_id": one, "status": "asleep"})
	callErr(t, cs, "list_recipients", map[string]any{"search": "ann@", "tag": "vip"})

	var card getRecipientOut
	decode(t, call(t, cs, "get_recipient", map[string]any{"email": "Ann@example.com"}), &card)
	if card.ListsTotal != 2 || len(card.Records) != 2 {
		t.Fatalf("card: %+v", card)
	}
	card = getRecipientOut{}
	decode(t, call(t, cs, "get_recipient", map[string]any{"email": "ann@example.com", "list_id": one}), &card)
	if r := card.Records; len(r) != 1 || r[0].Status != "unsubscribed" || r[0].UnsubscribedBy != "manual" || r[0].UnsubscribedAt == nil || r[0].Variables["city"] != "Berlin" {
		t.Errorf("record: %+v", r)
	}
	callErr(t, cs, "get_recipient", map[string]any{"email": "bob@example.com", "list_id": two})
	callErr(t, cs, "get_recipient", map[string]any{"email": "nobody@example.com"})
}

func TestRemoveAndUnsubscribeRecipients(t *testing.T) {
	d, srv := setup(t)
	maker := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list, other := newList(t, maker, "L"), newList(t, maker, "Other")
	addRecips(t, maker, list, false, rec("free@example.com"), rec("sent@example.com"), rec("bounced@example.com"), rec("keep@example.com"))
	addRecips(t, maker, other, false, rec("free@example.com"), rec("sent@example.com"))
	rr := repository.NewRecipientRepository(d)
	for _, q := range []string{
		`UPDATE recipients SET status = 'bounced' WHERE email = 'bounced@example.com'`,
		`INSERT INTO campaigns (id, name, from_email) VALUES ('c1', 'C', 'a@example.com')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	insertJobFor(t, d, "j1", "c1", list, "completed")
	if _, err := d.Exec(`INSERT INTO send_job_items (id, job_id, recipient_id, status) SELECT 'i1', 'j1', id, 'sent' FROM recipients WHERE email = 'sent@example.com' AND list_id = ?`, list); err != nil {
		t.Fatal(err)
	}
	l, _ := rr.GetListByID(list)
	if err := rr.MarkReviewed(list, "p@example.org", repository.ReviewToken(l)); err != nil {
		t.Fatal(err)
	}

	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecipRemove).Token)
	bulk := func(tool string, emails ...string) bulkRecipientsOut {
		t.Helper()
		var out bulkRecipientsOut
		raw := call(t, cs, tool, map[string]any{"list_id": list, "emails": emails})
		if strings.Contains(raw, "@example.com") {
			t.Errorf("%s: address shown without the pii right: %s", tool, raw)
		}
		decode(t, raw, &out)
		return out
	}

	out := bulk("remove_recipients", "Free@example.com", "sent@example.com", "bounced@example.com", "no@example.com", "free@example.com")
	if out.Done != 1 || len(out.Skipped) != 3 || out.ListTotal != 3 || out.ListActive != 2 {
		t.Errorf("remove: %+v", out)
	}
	if out.Skipped[0].Index != 1 {
		t.Errorf("history: %+v", out.Skipped)
	}
	for _, sk := range out.Skipped { // the reason must not tell who is in the list
		if sk.Reason != skipReasonHidden {
			t.Errorf("reason shown without the right: %+v", sk)
		}
	}
	seeing := connect(t, srv.URL, issue(t, d, models.MCPPermRecipRemove, models.MCPPermRecipView).Token)
	var full bulkRecipientsOut
	decode(t, call(t, seeing, "remove_recipients", map[string]any{"list_id": list, "emails": []string{"sent@example.com"}}), &full)
	if len(full.Skipped) != 1 || !strings.Contains(full.Skipped[0].Reason, "unsubscribe it instead") {
		t.Errorf("reason with the right: %+v", full)
	}
	if dbStatus(t, d, other, "free@example.com") != "active" || dbStatus(t, d, list, "bounced@example.com") != "bounced" {
		t.Error("another record was touched")
	}

	out = bulk("unsubscribe_recipients", "sent@example.com", "bounced@example.com", "no@example.com")
	if out.Done != 1 || len(out.Skipped) != 2 || out.ListTotal != 3 || out.ListActive != 1 {
		t.Errorf("unsubscribe: %+v", out)
	}
	if dbStatus(t, d, list, "sent@example.com") != "unsubscribed" || dbStatus(t, d, list, "bounced@example.com") != "bounced" || dbStatus(t, d, other, "sent@example.com") != "active" {
		t.Error("statuses are wrong")
	}
	u, _ := repository.NewUnsubscribeRepository(d).Get(list, "sent@example.com")
	if u == nil || u.SourceType != models.UnsubSourceManual || u.SourceID != "u1" {
		t.Errorf("journal: %+v", u)
	}
	if out = bulk("unsubscribe_recipients", "sent@example.com"); out.Done != 0 || len(out.Skipped) != 1 {
		t.Errorf("repeat: %+v", out)
	}

	// a smaller audience needs no new review
	if need, _ := rr.NeedsReview(list); need {
		t.Error("removing asked for a review")
	}
	callErr(t, cs, "remove_recipients", map[string]any{"list_id": list, "emails": []string{}})
	callErr(t, cs, "remove_recipients", map[string]any{"list_id": list, "emails": make([]string, maxBulkRecipients+1)})
	callErr(t, cs, "unsubscribe_recipients", map[string]any{"list_id": "nope", "emails": []string{"a@example.com"}})

	actions := map[string]int{}
	for _, a := range auditRows(t, d) {
		actions[a.Action]++
	}
	if actions["recipient_delete"] != 1 || actions["recipient_unsubscribe"] != 1 {
		t.Errorf("audit: %v", actions)
	}
}

package mcp

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// sendsSetup stores three sends; the first is of 1 December 23:30 UTC, written
// with another offset as a server in Moscow does.
func sendsSetup(t *testing.T) (*sql.DB, string, []*models.Send) {
	t.Helper()
	d, srv := setup(t)
	repo := repository.NewSendRepository(d)
	list := []*models.Send{
		{ToAddresses: `["ivan@gmail.com"]`, CCAddresses: `["boss@shop.ru"]`, Subject: "Заказ 1", Status: "sent", ServerName: "mx1", ClientIP: "10.0.0.9", ServerMsgID: "m-1"},
		{ToAddresses: `["petr@mail.ru"]`, Subject: "Заказ 2", Status: "failed", ServerName: "mx2", ErrorMessage: "550 5.1.1 <petr@mail.ru> user unknown"},
		{ToAddresses: `["anna@mail.ru"]`, Subject: "[TEST] News", Status: "queued", ServerName: "mx1", Kind: models.SendKindTest, ErrorMessage: "452 4.2.2 mailbox full"},
	}
	for i, at := range []string{"2026-12-02 02:30:00+03:00", "2026-12-02 10:00:00+00:00", "2026-12-03 10:00:00+00:00"} {
		s := list[i]
		s.FromAddress, s.SenderDomain = "shop@example.com", "example.com"
		if err := repo.Create(s); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Exec(`UPDATE sends SET created_at = ? WHERE id = ?`, at, s.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Exec(`UPDATE sends SET opened_at = created_at, open_count = 1, clicked_at = created_at, click_count = 1 WHERE id = ?`, list[0].ID); err != nil {
		t.Fatal(err)
	}
	for _, e := range [][]any{{"open", "", 1, "2026-12-02 03:00:00"}, {"click", "https://shop.ru/order?email=ivan@gmail.com", 0, "2026-12-02 04:00:00"}} {
		if _, err := d.Exec(`INSERT INTO email_events (type, source_type, source_id, email, url, is_machine, created_at) VALUES (?, 'send', ?, 'ivan@gmail.com', ?, ?, ?)`,
			e[0], list[0].ID, e[1], e[2], e[3]); err != nil {
			t.Fatal(err)
		}
	}
	return d, srv.URL, list
}

func TestListSendsFilters(t *testing.T) {
	d, url, _ := sendsSetup(t)
	full, plain := connect(t, url, issue(t, d, models.MCPPermPII).Token), connect(t, url, issue(t, d).Token)
	subjects := func(args map[string]any) string {
		t.Helper()
		var out listSendsOut
		decode(t, call(t, full, "list_sends", args), &out)
		var s []string
		for _, x := range out.Sends {
			s = append(s, x.Subject)
		}
		if out.Total != len(s) {
			t.Errorf("%v: total %d, %d shown", args, out.Total, len(s))
		}
		return strings.Join(s, ",")
	}
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"search": "IVAN@gmail"}, "Заказ 1"},
		{map[string]any{"search": "заказ"}, "Заказ 2,Заказ 1"},
		{map[string]any{"since": "2026-12-02", "until": "2026-12-03"}, "Заказ 2"},
		{map[string]any{"until": "2026-12-02"}, "Заказ 1"},
		{map[string]any{"since": "2026-12-02T00:00:00+03:00", "until": "2026-12-03T00:00:00+03:00"}, "Заказ 2,Заказ 1"},
		{map[string]any{"error_type": "address_not_found"}, "Заказ 2"},
		{map[string]any{"opened": "yes"}, "Заказ 1"},
		{map[string]any{"clicked": "no", "kind": "api"}, "Заказ 2"},
		{map[string]any{"template_id": "none"}, ""},
	} {
		if got := subjects(c.args); got != c.want {
			t.Errorf("%v: %q, want %q", c.args, got, c.want)
		}
	}
	if msg := callErr(t, full, "list_sends", map[string]any{"since": "yesterday"}); !strings.Contains(msg, "RFC3339") {
		t.Error(msg)
	}
	// without the right the search cannot tell whether an address was written to
	if msg := callErr(t, plain, "list_sends", map[string]any{"search": "ivan@gmail.com"}); !strings.Contains(msg, "right to see") {
		t.Error(msg)
	}
	var out listSendsOut
	if decode(t, call(t, plain, "list_sends", map[string]any{"search": "ivan"}), &out); out.Total != 0 {
		t.Errorf("found by address without pii: %+v", out)
	}
	if decode(t, call(t, plain, "list_sends", map[string]any{"search": "заказ"}), &out); out.Total != 2 {
		t.Errorf("by subject without pii: %d", out.Total)
	}
}

func TestGetSend(t *testing.T) {
	d, url, list := sendsSetup(t)
	full, plain := connect(t, url, issue(t, d, models.MCPPermPII).Token), connect(t, url, issue(t, d).Token)
	args := map[string]any{"id": list[0].ID}
	var out getSendOut
	decode(t, call(t, full, "get_send", args), &out)
	if out.Subject != "Заказ 1" || out.CC[0] != "boss@shop.ru" || out.ClientIP != "10.0.0.9" || out.MTAMessageID != "m-1" || out.OpenedAt == nil || len(out.Events) != 2 {
		t.Fatalf("send: %+v", out)
	}
	if e := out.Events[0]; e.Type != "click" || e.URL != "https://shop.ru/order?email=ivan@gmail.com" || e.Machine || !out.Events[1].Machine {
		t.Errorf("events: %+v", out.Events)
	}
	raw := call(t, plain, "get_send", args)
	for _, secret := range []string{"ivan", "boss", "10.0.0.9", "email="} {
		if strings.Contains(raw, secret) {
			t.Errorf("%q is shown without pii: %s", secret, raw)
		}
	}
	if !strings.Contains(raw, "https://shop.ru/order") {
		t.Errorf("no link: %s", raw)
	}
	if msg := callErr(t, full, "get_send", map[string]any{"id": "zzz"}); !strings.Contains(msg, "not found") {
		t.Error(msg)
	}
}

func TestGetSendStats(t *testing.T) {
	d, url, _ := sendsSetup(t)
	cs := connect(t, url, issue(t, d).Token)
	var out sendStatsOut
	raw := call(t, cs, "get_send_stats", nil)
	decode(t, raw, &out)
	if out.Total != 3 || out.Sent != 1 || out.Failed != 1 || out.Queued != 1 || out.Opened != 1 || out.Clicked != 1 || len(out.Errors) != 2 || strings.Contains(raw, "petr") {
		t.Errorf("all: %s", raw)
	}
	out = sendStatsOut{}
	decode(t, call(t, cs, "get_send_stats", map[string]any{"since": "2026-12-02", "until": "2026-12-03", "kind": "api"}), &out)
	if out.Total != 1 || out.Failed != 1 || len(out.Errors) != 1 || out.Errors[0].Type != "address_not_found" || out.Errors[0].Failed != 1 {
		t.Errorf("one day: %+v", out)
	}
	// nothing found is zeros, not an error
	out = sendStatsOut{}
	decode(t, call(t, cs, "get_send_stats", map[string]any{"since": "2027-01-01"}), &out)
	if out.Total != 0 || len(out.Errors) != 0 {
		t.Errorf("empty: %+v", out)
	}
}

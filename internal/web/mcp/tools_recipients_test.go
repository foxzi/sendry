package mcp

import (
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

func newList(t *testing.T, cs *sdk.ClientSession, name string) string {
	t.Helper()
	var out createListOut
	decode(t, call(t, cs, "create_recipient_list", map[string]any{"name": name}), &out)
	return out.ID
}

func rec(email string) map[string]any { return map[string]any{"email": email} }

func addRecips(t *testing.T, cs *sdk.ClientSession, list string, update bool, items ...map[string]any) addRecipientsOut {
	t.Helper()
	var out addRecipientsOut
	decode(t, call(t, cs, "add_recipients", map[string]any{"list_id": list, "recipients": items, "update_existing": update}), &out)
	return out
}

func dbStatus(t *testing.T, d *sql.DB, list, email string) string {
	t.Helper()
	var st string
	if err := d.QueryRow(`SELECT status FROM recipients WHERE list_id = ? AND email = ?`, list, email).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestRecipientToolsNeedRecipientsPermission(t *testing.T) {
	d, srv := setup(t)
	without := listToolNames(t, connect(t, srv.URL, issue(t, d, models.MCPPermTemplates).Token))
	for _, n := range []string{"create_recipient_list", "add_recipients", "import_recipients_csv"} {
		if slices.Contains(without, n) {
			t.Errorf("%s exposed without recipients", n)
		}
	}
	with := listToolNames(t, connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token))
	for _, n := range []string{"create_recipient_list", "add_recipients", "import_recipients_csv"} {
		if !slices.Contains(with, n) {
			t.Errorf("%s missing with recipients", n)
		}
	}
}

func TestCreateRecipientList(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	id := newList(t, cs, "Customers")
	l, _ := repository.NewRecipientRepository(d).GetListByID(id)
	if l == nil || l.Name != "Customers" || l.SourceType != "manual" {
		t.Fatalf("list: %+v", l)
	}
	// duplicate names are allowed, like in the UI
	if id2 := newList(t, cs, "Customers"); id2 == id {
		t.Error("same id")
	}
	if msg := callErr(t, cs, "create_recipient_list", map[string]any{"name": "  "}); !strings.Contains(msg, "name is required") {
		t.Errorf("empty name: %s", msg)
	}
	if msg := callErr(t, cs, "create_recipient_list", map[string]any{"name": strings.Repeat("x", 201)}); !strings.Contains(msg, "longer") {
		t.Errorf("long name: %s", msg)
	}
	var found bool
	for _, a := range auditRows(t, d) {
		if a.Action == "create" && a.EntityType == "recipient_list" && a.EntityID == id {
			found = true
			if !strings.Contains(a.Details, `"source":"mcp"`) || !strings.Contains(a.Details, `"token":"t"`) || !strings.Contains(a.Details, `"token_id"`) {
				t.Errorf("audit details: %s", a.Details)
			}
		}
	}
	if !found {
		t.Error("no audit row")
	}
}

func TestAddRecipients(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")

	out := addRecips(t, cs, list, false,
		rec("Alice@Example.com"), rec(" alice@example.com "), // dedupe
		map[string]any{"email": "bob@example.com", "name": "Bob", "variables": map[string]any{"city": "Berlin"}},
		rec("not-an-email"), rec("carol@nodot"), rec(""), rec("Name <x@example.com>"))
	if out.Added != 2 || out.Invalid != 4 || out.ListTotal != 2 || out.ListActive != 2 {
		t.Fatalf("first add: %+v", out)
	}
	if len(out.InvalidEntries) != 4 || out.InvalidEntries[0].Index != 3 || out.InvalidEntries[0].Email != "" {
		t.Errorf("invalid entries (no pii): %+v", out.InvalidEntries)
	}
	for _, e := range out.InvalidEntries {
		if e.Email != "" {
			t.Errorf("address leaked without pii: %+v", e)
		}
	}
	// "carol@nodot" and "Name <x@example.com>" keep only a domain
	if out.InvalidEntries[1].Domain != "nodot" || out.InvalidEntries[3].Domain != "" {
		t.Errorf("domains: %+v", out.InvalidEntries)
	}

	// second call: existing left alone without update_existing
	out = addRecips(t, cs, list, false, map[string]any{"email": "bob@example.com", "name": "Robert"}, rec("dave@example.com"))
	if out.Added != 1 || out.Existing != 1 || out.Updated != 0 {
		t.Errorf("second add: %+v", out)
	}
	var name string
	d.QueryRow(`SELECT name FROM recipients WHERE list_id = ? AND email = 'bob@example.com'`, list).Scan(&name)
	if name != "Bob" {
		t.Errorf("name changed without update_existing: %q", name)
	}
	// with update_existing
	out = addRecips(t, cs, list, true, map[string]any{"email": "bob@example.com", "name": "Robert", "variables": map[string]any{"plan": "pro"}})
	if out.Updated != 1 {
		t.Errorf("update: %+v", out)
	}
	var vars string
	d.QueryRow(`SELECT name, variables FROM recipients WHERE list_id = ? AND email = 'bob@example.com'`, list).Scan(&name, &vars)
	if name != "Robert" || !strings.Contains(vars, "Berlin") || !strings.Contains(vars, "pro") {
		t.Errorf("merge: %q %q", name, vars)
	}
}

func TestAddRecipientsNeverReactivates(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	addRecips(t, cs, list, false, rec("a@example.com"), rec("b@example.com"))
	if _, err := d.Exec(`UPDATE recipients SET status = 'unsubscribed' WHERE list_id = ? AND email = 'a@example.com'`, list); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE recipients SET status = 'bounced' WHERE list_id = ? AND email = 'b@example.com'`, list); err != nil {
		t.Fatal(err)
	}
	out := addRecips(t, cs, list, true, map[string]any{"email": "A@example.com", "name": "New"}, rec("b@example.com"))
	if out.Unsubscribed != 2 || out.Added != 0 || out.Updated != 0 {
		t.Errorf("counters: %+v", out)
	}
	if dbStatus(t, d, list, "a@example.com") != "unsubscribed" || dbStatus(t, d, list, "b@example.com") != "bounced" {
		t.Error("status changed")
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM recipients WHERE list_id = ? AND name = 'New'`, list).Scan(&n)
	if n != 0 {
		t.Error("an inactive address was edited")
	}
}

func TestAddRecipientsPII(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip, models.MCPPermPII).Token)
	list := newList(t, cs, "L")
	out := addRecips(t, cs, list, false, rec("bad address@example.com"))
	if out.Invalid != 1 || len(out.InvalidEntries) != 1 || out.InvalidEntries[0].Email != "bad address@example.com" || out.InvalidEntries[0].Domain != "" {
		t.Errorf("with pii: %+v", out)
	}
	// without pii, only the domain
	cs2 := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	out = addRecips(t, cs2, list, false, rec("bad address@example.com"))
	if e := out.InvalidEntries[0]; e.Email != "" || e.Domain != "example.com" {
		t.Errorf("no pii: %+v", e)
	}
}

func TestAddRecipientsLimitsAndErrors(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	many := make([]map[string]any, repository.MaxRecipientsPerCall+1)
	for i := range many {
		many[i] = rec("u@example.com")
	}
	if msg := callErr(t, cs, "add_recipients", map[string]any{"list_id": list, "recipients": many}); !strings.Contains(msg, "too many") {
		t.Errorf("cap: %s", msg)
	}
	if msg := callErr(t, cs, "add_recipients", map[string]any{"list_id": list, "recipients": []map[string]any{}}); !strings.Contains(msg, "recipients is required") {
		t.Errorf("empty: %s", msg)
	}
	if msg := callErr(t, cs, "add_recipients", map[string]any{"list_id": "nope", "recipients": []map[string]any{rec("a@example.com")}}); !strings.Contains(msg, "not found") {
		t.Errorf("missing list: %s", msg)
	}
	// long name and too many variables are reported per entry
	vars := map[string]any{}
	for i := 0; i < repository.MaxVars+1; i++ {
		vars[strings.Repeat("k", 3)+string(rune('a'+i%26))+strings.Repeat("z", i/26)] = 1
	}
	out := addRecips(t, cs, list, false,
		map[string]any{"email": "a@example.com", "name": strings.Repeat("n", 201)},
		map[string]any{"email": "b@example.com", "variables": vars})
	if out.Added != 0 || out.Invalid != 2 {
		t.Errorf("per-entry limits: %+v", out)
	}
	// over 100 invalid entries are counted but the report is cut
	bad := make([]map[string]any, 150)
	for i := range bad {
		bad[i] = rec("bad")
	}
	out = addRecips(t, cs, list, false, bad...)
	if out.Invalid != 150 || len(out.InvalidEntries) != maxInvalidOut || !out.InvalidTruncated {
		t.Errorf("truncation: %d %d %v", out.Invalid, len(out.InvalidEntries), out.InvalidTruncated)
	}
}

func TestAddRecipientsAudit(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	addRecips(t, cs, list, false, rec("secret.person@example.com"), rec("bad"))
	var found bool
	for _, a := range auditRows(t, d) {
		if a.Action != "recipients_add" {
			continue
		}
		found = true
		if a.EntityType != "recipient_list" || a.EntityID != list {
			t.Errorf("audit entity: %+v", a)
		}
		for _, want := range []string{`"added":1`, `"invalid":1`, `"source":"mcp"`, `"token":"t"`} {
			if !strings.Contains(a.Details, want) {
				t.Errorf("audit details lack %s: %s", want, a.Details)
			}
		}
		if strings.Contains(a.Details, "secret.person") || strings.Contains(a.Details, "@") {
			t.Errorf("address in audit: %s", a.Details)
		}
	}
	if !found {
		t.Error("no audit row")
	}
}

const sampleCSV = "email;name;status;city\nJohn@example.com;John Doe;active;Berlin\njane@example.com;Jane;unsubscribed;Paris\nbob@example.com;Bob;weird;\n;;;\n"

func importCSV(t *testing.T, cs *sdk.ClientSession, args map[string]any) importCSVOut {
	t.Helper()
	var out importCSVOut
	decode(t, call(t, cs, "import_recipients_csv", args), &out)
	return out
}

func TestImportCSVIgnoresStatusesByDefault(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	out := importCSV(t, cs, map[string]any{"list_id": list, "csv": sampleCSV})
	if out.Total != 4 || out.Imported != 3 || out.Skipped != 1 || out.Statuses["active"] != 3 || len(out.Statuses) != 1 ||
		len(out.Variables) != 1 || out.Variables[0] != "city" || out.ListTotal != 3 || out.ListActive != 3 || len(out.Errors) != 0 {
		t.Errorf("result: %+v", out)
	}
	for _, e := range []string{"john@example.com", "jane@example.com", "bob@example.com"} {
		if dbStatus(t, d, list, e) != "active" {
			t.Errorf("%s is not active", e)
		}
	}
	// the status column cannot suppress an existing address either
	call(t, cs, "import_recipients_csv", map[string]any{"list_id": list, "csv": "email,status\njohn@example.com,blocked\n"})
	if dbStatus(t, d, list, "john@example.com") != "active" {
		t.Error("status column applied by default")
	}
	var found bool
	for _, a := range auditRows(t, d) {
		if a.Action == "recipients_import" {
			if a.EntityType != "recipient_list" || !strings.Contains(a.Details, `"source":"mcp"`) || strings.Contains(a.Details, "@") {
				t.Errorf("audit: %+v", a)
			}
			found = found || (strings.Contains(a.Details, `"imported":3`) && strings.Contains(a.Details, `"statuses":{"active":3}`) && strings.Contains(a.Details, `"apply_statuses":false`))
		}
	}
	if !found {
		t.Error("no audit row with the first import counts")
	}
}

func TestImportCSVApplyStatuses(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	out := importCSV(t, cs, map[string]any{"list_id": list, "csv": sampleCSV, "apply_statuses": true})
	if out.Imported != 2 || out.Skipped != 2 || out.Statuses["active"] != 1 || out.Statuses["unsubscribed"] != 1 || out.ListTotal != 2 || out.ListActive != 1 {
		t.Errorf("result: %+v", out)
	}
	if dbStatus(t, d, list, "jane@example.com") != "unsubscribed" {
		t.Error("status not applied")
	}
	// the unknown value is reported by count only
	if len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "status value that is not known") || strings.Contains(out.Errors[0], "weird") {
		t.Errorf("errors: %v", out.Errors)
	}
	// an old export saying "active" must not bring back an unsubscribed address
	importCSV(t, cs, map[string]any{"list_id": list, "csv": "email,status\njane@example.com,active\n", "apply_statuses": true})
	if dbStatus(t, d, list, "jane@example.com") != "unsubscribed" {
		t.Error("unsubscribed address reactivated by import")
	}
	var found bool
	for _, a := range auditRows(t, d) {
		found = found || (a.Action == "recipients_import" && strings.Contains(a.Details, `"unsubscribed":1`) && strings.Contains(a.Details, `"apply_statuses":true`))
	}
	if !found {
		t.Error("audit lacks per-status counts")
	}
}

func TestImportCSVStrictRows(t *testing.T) {
	d, srv := setup(t)
	pii := connect(t, srv.URL, issue(t, d, models.MCPPermRecip, models.MCPPermPII).Token)
	list := newList(t, pii, "L")
	csv := "email,name,city\n" +
		"not-an-address,A,x\n" +
		"\"ok@example.com\nbcc: evil@example.com\",B,x\n" +
		"good@example.com," + strings.Repeat("n", 201) + ",x\n" +
		"fine@example.com,Fine," + strings.Repeat("v", 2001) + "\n" +
		"secret.person@nodot,C,x\n" +
		"ok2@example.com,Ok,Berlin\n"
	for _, cs := range []*sdk.ClientSession{pii, connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)} {
		out := importCSV(t, cs, map[string]any{"list_id": list, "csv": csv})
		if out.Total != 6 || out.Imported != 1 || out.Skipped != 5 || len(out.Errors) != 5 {
			t.Fatalf("result: %+v", out)
		}
		joined := strings.Join(out.Errors, "\n")
		for _, bad := range []string{"not-an-address", "evil", "secret.person", "good@", "fine@"} {
			if strings.Contains(joined, bad) {
				t.Errorf("address %q in the output: %s", bad, joined)
			}
		}
		if !strings.HasPrefix(out.Errors[0], "line 2: ") || !strings.HasPrefix(out.Errors[1], "line 3: ") || !strings.HasPrefix(out.Errors[4], "line 7: ") {
			t.Errorf("lines are not numbered: %v", out.Errors)
		}
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM recipients WHERE list_id = ? AND (email LIKE '%' || char(10) || '%' OR email = 'not-an-address')`, list).Scan(&n)
	if n != 0 {
		t.Errorf("garbage stored: %d", n)
	}
}

func TestImportCSVLimits(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")

	// too many variable columns
	hdr := "email"
	for i := 0; i < 51; i++ {
		hdr += fmt.Sprintf(",c%d", i)
	}
	if msg := callErr(t, cs, "import_recipients_csv", map[string]any{"list_id": list, "csv": hdr + "\na@example.com\n"}); !strings.Contains(msg, "too many variable columns") {
		t.Errorf("wide: %s", msg)
	}
	// a column that is not a variable name
	if msg := callErr(t, cs, "import_recipients_csv", map[string]any{"list_id": list, "csv": "email,{{bad}}\na@example.com,1\n"}); !strings.Contains(msg, "not a valid variable name") {
		t.Errorf("bad column: %s", msg)
	}
	// too many rows: refused before anything is written
	var b strings.Builder
	b.WriteString("email\n")
	for i := 0; i < maxCSVRows+1; i++ {
		fmt.Fprintf(&b, "u%d@example.com\n", i)
	}
	if msg := callErr(t, cs, "import_recipients_csv", map[string]any{"list_id": list, "csv": b.String()}); !strings.Contains(msg, "too many rows") {
		t.Errorf("long: %s", msg)
	}
	var n int
	d.QueryRow(`SELECT COUNT(*) FROM recipients WHERE list_id = ?`, list).Scan(&n)
	if n != 0 {
		t.Errorf("a refused import wrote %d rows", n)
	}
	// exactly the limit goes through
	b.Reset()
	b.WriteString("email\n")
	for i := 0; i < maxCSVRows; i++ {
		fmt.Fprintf(&b, "u%d@example.com\n", i)
	}
	if out := importCSV(t, cs, map[string]any{"list_id": list, "csv": b.String()}); out.Imported != maxCSVRows || out.ListTotal != maxCSVRows {
		t.Errorf("at the limit: %+v", out)
	}
}

func TestImportCSVVariablesCapped(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	hdr := "email"
	for i := 0; i < 50; i++ {
		hdr += fmt.Sprintf(",c%d", i)
	}
	out := importCSV(t, cs, map[string]any{"list_id": list, "csv": hdr + "\na@example.com\n"})
	if len(out.Variables) != 50 || out.VarsTruncated {
		t.Errorf("variables: %d %v", len(out.Variables), out.VarsTruncated)
	}
}

func TestImportCSVErrors(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"missing list", map[string]any{"list_id": "nope", "csv": "email\na@example.com\n"}, "not found"},
		{"no list id", map[string]any{"list_id": " ", "csv": "email\na@example.com\n"}, "list_id is required"},
		{"empty", map[string]any{"list_id": list, "csv": " \n"}, "csv is required"},
		{"no email column", map[string]any{"list_id": list, "csv": "name,city\nBob,Paris\n"}, "email column not found"},
		{"too big", map[string]any{"list_id": list, "csv": "email\n" + strings.Repeat("a@example.com\n", maxCSVBytes/14+1)}, "split it"},
	}
	for _, c := range cases {
		if msg := callErr(t, cs, "import_recipients_csv", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s: %s", c.name, msg)
		}
	}
	if msg := callErr(t, cs, "import_recipients_csv", map[string]any{"list_id": strings.Repeat("x", 500), "csv": "email\na@example.com\n"}); len(msg) > 200 {
		t.Errorf("list id echoed in full: %d bytes", len(msg))
	}
}

func TestDomainOf(t *testing.T) {
	for in, want := range map[string]string{
		"a@Example.COM":        "example.com",
		"a@example.com, b@x.y": "",
		"a@exa mple.com":       "",
		"Name <a@example.com>": "",
		"a@":                   "",
		"nodomain":             "",
		"a@ex_ample.com":       "",
	} {
		if got := domainOf(in); got != want {
			t.Errorf("domainOf(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestAddRecipientsNullStatusAndVariableRules(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip).Token)
	list := newList(t, cs, "L")
	addRecips(t, cs, list, false, rec("a@example.com"), rec("b@example.com"))
	if _, err := d.Exec(`UPDATE recipients SET status = NULL WHERE list_id = ? AND email = 'a@example.com'`, list); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE recipients SET status = '' WHERE list_id = ? AND email = 'b@example.com'`, list); err != nil {
		t.Fatal(err)
	}
	out := addRecips(t, cs, list, false, rec("a@example.com"), rec("b@example.com"))
	if out.Existing != 2 || out.Added != 0 {
		t.Errorf("NULL/empty status is active: %+v", out)
	}

	// variable names and values follow the card's rules
	bad := []map[string]any{
		{"email": "c1@example.com", "variables": map[string]any{"{{bad}}": "x"}},
		{"email": "c2@example.com", "variables": map[string]any{"1st": "x"}},
		{"email": "c3@example.com", "variables": map[string]any{"k": strings.Repeat("v", 2001)}},
		{"email": "c4@example.com", "variables": map[string]any{"k": map[string]any{"nested": 1}}},
	}
	out = addRecips(t, cs, list, false, bad...)
	if out.Added != 0 || out.Invalid != 4 {
		t.Errorf("variable rules: %+v", out)
	}
	// update_existing refuses a merge that would pass 50 variables
	first := map[string]any{}
	for i := 0; i < 40; i++ {
		first[fmt.Sprintf("a%d", i)] = i
	}
	addRecips(t, cs, list, false, map[string]any{"email": "v@example.com", "variables": first})
	more := map[string]any{}
	for i := 0; i < 20; i++ {
		more[fmt.Sprintf("b%d", i)] = i
	}
	out = addRecips(t, cs, list, true, map[string]any{"email": "v@example.com", "variables": more})
	if out.Updated != 0 || out.TooManyVars != 1 {
		t.Errorf("merge cap: %+v", out)
	}
}

// Every MCP tool that creates or changes a list marks it with the data, and
// the guard refuses a pilot to it until a person reviews it again.
func TestMCPToolsMarkListAndGuardRefuses(t *testing.T) {
	d, srv := setup(t)
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermRecip, models.MCPPermRead).Token)
	rr := repository.NewRecipientRepository(d)
	refused := func(id string) bool {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO campaigns (id, name, from_email) VALUES (?, 'c', 'a@example.com') ON CONFLICT DO NOTHING`, "camp"); err != nil {
			t.Fatal(err)
		}
		job := &models.SendJob{CampaignID: "camp", RecipientListID: id, DryRun: true, DryRunLimit: 5, MCPUserID: "u", Servers: "[]"}
		err := repository.NewJobRepository(d).LaunchJob(job, nil, 0, &repository.LaunchGuard{ListNotFromMCP: true})
		ref, ok := err.(*repository.LaunchRefused)
		if err != nil && !ok {
			t.Fatal(err)
		}
		return ok && ref.Reason == repository.LaunchListFromMCP
	}
	review := func(id string) {
		t.Helper()
		l, _ := rr.GetListByID(id)
		if err := rr.MarkReviewed(id, "p@example.org", repository.ReviewToken(l)); err != nil {
			t.Fatal(err)
		}
	}
	// the audit insert is not what marks the list: drop the journal
	if _, err := d.Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON audit_log BEGIN SELECT RAISE(ABORT, 'busy'); END`); err != nil {
		t.Fatal(err)
	}
	marked := func(id string) bool {
		var n int
		d.QueryRow(`SELECT COUNT(*) FROM recipient_lists WHERE id = ? AND mcp_changed_at IS NOT NULL`, id).Scan(&n)
		return n == 1
	}

	id := newList(t, cs, "L")
	if !marked(id) || !refused(id) {
		t.Fatal("create_recipient_list does not mark the list")
	}
	review(id)
	if refused(id) {
		t.Fatal("refused after the review")
	}
	addRecips(t, cs, id, false, rec("a@example.org"))
	if !refused(id) {
		t.Fatal("add_recipients does not block the pilot")
	}
	review(id)
	importCSV(t, cs, map[string]any{"list_id": id, "csv": "email\nb@example.org\n"})
	if !refused(id) {
		t.Fatal("import_recipients_csv does not block the pilot")
	}
	out := call(t, cs, "list_recipient_lists", nil)
	if !strings.Contains(out, `"pilot_allowed":false`) {
		t.Errorf("pilot_allowed: %s", out)
	}
}

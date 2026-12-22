package repository

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func TestRecipientRepository_EmailNormalized(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	repo := NewRecipientRepository(db)

	r := &models.Recipient{ListID: "l1", Email: "  User@Example.ORG ", Name: "One"}
	if err := repo.AddRecipient(r); err != nil {
		t.Fatal(err)
	}
	// the same address in another case is the same recipient; its status is kept
	mustExec(t, db, `UPDATE recipients SET status = 'unsubscribed'`)
	if err := repo.AddRecipient(&models.Recipient{ListID: "l1", Email: "user@example.org", Name: "Two"}); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ImportCSV("l1", strings.NewReader("email,name\nUSER@example.org,Three\nNew@Example.org,New\n")); err != nil {
		t.Fatal(err)
	}

	recs, total, err := repo.ListRecipients(models.RecipientFilter{ListID: "l1"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, rec := range recs {
		got[rec.Email] = rec.Name + "/" + rec.Status
	}
	if total != 2 || got["user@example.org"] != "Three/unsubscribed" || got["new@example.org"] != "New/active" {
		t.Errorf("recipients = %v", got)
	}
}

// The app lowers emails the way SQLite lower() does (ASCII only), so the
// unique (list_id, lower(email)) index and the lookups agree on non-ASCII.
func TestNormalizeEmailMatchesSQLiteLower(t *testing.T) {
	db := setupTestDB(t)
	for _, e := range []string{"  User@Example.COM ", "Ä@X.com", "ÄÖ@Пример.РФ"} {
		var lower string
		if err := db.QueryRow(`SELECT lower(trim(?))`, e).Scan(&lower); err != nil {
			t.Fatal(err)
		}
		if got := NormalizeEmail(e); got != lower {
			t.Errorf("NormalizeEmail(%q) = %q, SQLite lower = %q", e, got, lower)
		}
	}
}

func TestRecipientRepository_UpsertAndCounts(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	repo := NewRecipientRepository(db)
	repo.AddRecipient(&models.Recipient{ListID: "l1", Email: "u@x.com", Name: "U", Variables: `{"a":"1"}`})
	repo.AddRecipient(&models.Recipient{ListID: "l1", Email: "gone@x.com", Status: "unsubscribed"})

	res, err := repo.UpsertRecipients("l1", []RecipientUpsert{
		{Email: "u@x.com", Name: "", Variables: map[string]any{"b": "2"}},
		{Email: "gone@x.com", Name: "N"},
		{Email: "new@x.com", Name: "New"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if *res != (UpsertResult{Added: 1, Updated: 1, Unsubscribed: 1}) {
		t.Errorf("res = %+v", res)
	}
	var name, vars, status string
	db.QueryRow(`SELECT name, variables, status FROM recipients WHERE email='u@x.com'`).Scan(&name, &vars, &status)
	if name != "U" || !strings.Contains(vars, `"a":"1"`) || !strings.Contains(vars, `"b":"2"`) {
		t.Errorf("merge: %q %q", name, vars)
	}
	db.QueryRow(`SELECT status FROM recipients WHERE email='gone@x.com'`).Scan(&status)
	if status != "unsubscribed" {
		t.Errorf("reactivated: %s", status)
	}

	counts, err := repo.ListCountsByList()
	if err != nil {
		t.Fatal(err)
	}
	if counts["l1"] != (ListCounts{Total: 3, Active: 2, Unsubscribed: 1}) {
		t.Errorf("counts = %+v", counts)
	}

	if err := repo.DeleteRecipientByEmail("l1", "NEW@x.com"); err != nil {
		t.Fatal(err)
	}
	if err := repo.DeleteRecipientByEmail("l1", "new@x.com"); err != ErrRecipientNotInList {
		t.Errorf("err = %v", err)
	}
	if err := repo.DeleteRecipientByEmail("l1", "gone@x.com"); err != ErrRecipientUnsubscribed {
		t.Errorf("err = %v", err)
	}
	var total int
	db.QueryRow(`SELECT total_count FROM recipient_lists WHERE id='l1'`).Scan(&total)
	if total != 2 {
		t.Errorf("total_count = %d", total)
	}
}

// A file of tens of thousands of rows must import well within the 30s
// request timeout; rows past a batch boundary and duplicates must be kept right.
func TestRecipientRepository_ImportCSVLarge(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	repo := NewRecipientRepository(db)

	const n = 15000
	var b strings.Builder
	b.WriteString("email,name\n")
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "user%d@example.org,User %d\n", i, i)
	}
	// the same addresses again in another case, and an empty email
	b.WriteString("USER0@example.org,Renamed\nUser14999@Example.org,\n,nobody\n")

	start := time.Now()
	res, err := repo.ImportCSV("l1", strings.NewReader(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("imported %d rows in %s", res.Total, time.Since(start))

	if res.Total != n+3 || res.Imported != n+2 || res.Skipped != 1 || len(res.Errors) != 0 {
		t.Fatalf("result: total=%d imported=%d skipped=%d errors=%v", res.Total, res.Imported, res.Skipped, res.Errors)
	}
	var total, active int
	if err := db.QueryRow(`SELECT total_count, active_count FROM recipient_lists WHERE id = 'l1'`).Scan(&total, &active); err != nil {
		t.Fatal(err)
	}
	if total != n || active != n {
		t.Errorf("list counts: total=%d active=%d, want %d", total, active, n)
	}
	var name string
	if err := db.QueryRow(`SELECT name FROM recipients WHERE email = 'user0@example.org'`).Scan(&name); err != nil || name != "Renamed" {
		t.Errorf("duplicate row should update the name: %q %v", name, err)
	}
	if err := db.QueryRow(`SELECT name FROM recipients WHERE email = 'user14999@example.org'`).Scan(&name); err != nil || name != "User 14999" {
		t.Errorf("empty name should keep the old one: %q %v", name, err)
	}
}

func TestRecipientRepository_CampaignsUsingLists(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'used', 'manual'), ('l2', 'free', 'manual')`)
	mustExec(t, db, `INSERT INTO campaigns (id, name, from_email) VALUES ('c1', 'Beta', 'a@x.org'), ('c2', 'Alpha', 'a@x.org')`)
	// two jobs of one campaign give it once
	mustExec(t, db, `INSERT INTO send_jobs (id, campaign_id, recipient_list_id) VALUES ('j1', 'c1', 'l1'), ('j2', 'c1', 'l1'), ('j3', 'c2', 'l1')`)
	repo := NewRecipientRepository(db)

	used, err := repo.CampaignsUsingLists([]string{"l1", "l2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := used["l1"]; len(got) != 2 || got[0].Name != "Alpha" || got[1].ID != "c1" {
		t.Errorf("l1: %+v", got)
	}
	if got := used["l2"]; len(got) != 0 {
		t.Errorf("l2 must be free: %+v", got)
	}
	if err := repo.DeleteList("l1"); err != ErrInUse {
		t.Errorf("deleting a used list: %v", err)
	}
}

// failingReader returns its data, then an error instead of EOF: an upload
// that broke off.
type failingReader struct{ r io.Reader }

func (f *failingReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err == io.EOF {
		return n, errors.New("connection reset")
	}
	return n, err
}

// An import that fails after a batch was saved must stop (not loop on the
// same read error) and leave the list counts matching the rows saved.
func TestRecipientRepository_ImportCSVFailsMidway(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	repo := NewRecipientRepository(db)

	var b strings.Builder
	b.WriteString("email\n")
	for i := 0; i < 1500; i++ {
		fmt.Fprintf(&b, "u%d@example.org\n", i)
	}
	if _, err := repo.ImportCSV("l1", &failingReader{strings.NewReader(b.String())}); err == nil {
		t.Fatal("a broken upload must fail the import")
	}
	var rows, total int
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM recipients), total_count FROM recipient_lists WHERE id = 'l1'`).Scan(&rows, &total); err != nil {
		t.Fatal(err)
	}
	if rows != importBatchSize || total != rows {
		t.Errorf("rows=%d total_count=%d, want both %d", rows, total, importBatchSize)
	}
}

// A SendPulse-like export: ";" separator, BOM, Russian headers and statuses,
// extra columns as variables; inactive addresses stay inactive.
func TestRecipientRepository_ImportCSVStatuses(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	repo := NewRecipientRepository(db)

	// already in the list: one unsubscribed, one active with a variable
	mustExec(t, db, `INSERT INTO recipients (id, list_id, email, name, variables, status) VALUES
		('r1', 'l1', 'gone@example.org', '', '', 'unsubscribed'),
		('r2', 'l1', 'kept@example.org', '', '{"Plan":"pro"}', 'active')`)

	file := "\xef\xbb\xbfEmail;Имя;Статус;Город;Теги;Дата добавления\n" +
		"a@example.org;Анна;Активный;Москва;vip, new;15.03.2024\n" +
		"b@example.org;;Отписан;;;\n" +
		"c@example.org;;Жалоба на спам;;;\n" +
		"d@example.org;;Hard bounce;;;\n" +
		"e@example.org;;В чёрном списке;;;\n" +
		"f@example.org;;Не подтверждён;;;\n" +
		"g@example.org;;Не подтверждён;;;\n" +
		"gone@example.org;;active;;;\n" +
		"kept@example.org;;Отписан;Казань;;\n"
	res, err := repo.ImportCSV("l1", strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 9 || res.Imported != 7 || res.Skipped != 2 {
		t.Errorf("total %d imported %d skipped %d", res.Total, res.Imported, res.Skipped)
	}
	if len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "Не подтверждён") || !strings.Contains(res.Errors[0], "2 rows") {
		t.Errorf("errors %v", res.Errors)
	}
	if strings.Join(res.Variables, ",") != "Город" {
		t.Errorf("variables %v", res.Variables)
	}

	want := map[string]string{
		"a@example.org":    "active",
		"b@example.org":    "unsubscribed",
		"c@example.org":    "complained",
		"d@example.org":    "bounced",
		"e@example.org":    "blocked",
		"gone@example.org": "unsubscribed", // the file does not bring it back
		"kept@example.org": "unsubscribed",
	}
	for email, st := range want {
		var got string
		if err := db.QueryRow(`SELECT status FROM recipients WHERE list_id = 'l1' AND email = ?`, email).Scan(&got); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
		if got != st {
			t.Errorf("%s: status %q, want %q", email, got, st)
		}
	}
	var n int
	db.QueryRow(`SELECT COUNT(*) FROM recipients WHERE email IN ('f@example.org', 'g@example.org')`).Scan(&n)
	if n != 0 {
		t.Errorf("%d rows with an unknown status imported", n)
	}

	var name, vars, tags string
	var created time.Time
	db.QueryRow(`SELECT name, variables, tags, created_at FROM recipients WHERE email = 'a@example.org'`).Scan(&name, &vars, &tags, &created)
	if name != "Анна" || vars != `{"Город":"Москва"}` || tags != `["vip","new"]` || created.Format("2006-01-02") != "2024-03-15" {
		t.Errorf("a: name %q vars %s tags %s created %s", name, vars, tags, created)
	}
	// variables are merged into the stored ones
	db.QueryRow(`SELECT variables FROM recipients WHERE email = 'kept@example.org'`).Scan(&vars)
	if vars != `{"Plan":"pro","Город":"Казань"}` {
		t.Errorf("kept: vars %s", vars)
	}

	// journal: the new unsubscribes from the file, not the earlier one
	rows, err := db.Query(`SELECT email, source_type FROM unsubscribes WHERE list_id = 'l1' ORDER BY email`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var e, src string
		rows.Scan(&e, &src)
		got = append(got, e+":"+src)
	}
	if strings.Join(got, " ") != "b@example.org:import kept@example.org:import" {
		t.Errorf("unsubscribes %v", got)
	}

	// an inactive address cannot be deleted
	if err := repo.DeleteRecipient("r1", "l1"); !errors.Is(err, ErrRecipientUnsubscribed) {
		t.Errorf("delete unsubscribed: %v", err)
	}
}

// A failure after a saved batch returns what was saved together with the error.
func TestRecipientRepository_ImportCSVWithPartialResult(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	repo := NewRecipientRepository(db)

	var b strings.Builder
	b.WriteString("email\n")
	for i := 0; i < 1500; i++ {
		fmt.Fprintf(&b, "u%d@example.org\n", i)
	}
	res, err := repo.ImportCSVWith("l1", &failingReader{strings.NewReader(b.String())}, ImportOptions{Strict: true})
	if err == nil || res == nil || res.Imported < importBatchSize {
		t.Fatalf("res=%+v err=%v, want the partial result and an error", res, err)
	}
}

func TestRecipientRepository_UpsertNullStatusIsActive(t *testing.T) {
	db := setupTestDB(t)
	mustExec(t, db, `INSERT INTO recipient_lists (id, name, source_type) VALUES ('l1', 'list', 'manual')`)
	mustExec(t, db, `INSERT INTO recipients (id, list_id, email, status) VALUES ('r1', 'l1', 'a@example.org', NULL)`)
	repo := NewRecipientRepository(db)
	res, err := repo.UpsertRecipients("l1", []RecipientUpsert{{Email: "a@example.org"}}, false)
	if err != nil || res.Existing != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

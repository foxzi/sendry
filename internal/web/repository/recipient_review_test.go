package repository

import (
	"strings"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

func guardReason(t *testing.T, jobs *JobRepository, c *models.Campaign, list string) LaunchReason {
	t.Helper()
	job := &models.SendJob{CampaignID: c.ID, RecipientListID: list, DryRun: true, DryRunLimit: 5, MCPUserID: "u1", Servers: "[]"}
	err := jobs.LaunchJob(job, nil, 0, &LaunchGuard{ListNotFromMCP: true})
	if ref, ok := err.(*LaunchRefused); ok {
		return ref.Reason
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0
}

func tokenOf(t *testing.T, rec *RecipientRepository, id string) string {
	t.Helper()
	l, err := rec.GetListByID(id)
	if err != nil || l == nil {
		t.Fatal(err)
	}
	return ReviewToken(l)
}

func TestListNotFromMCPReview(t *testing.T) {
	jobs, c, list := launchFixture(t)
	rec := NewRecipientRepository(jobs.db)
	setMCP := func(at string) {
		t.Helper()
		if _, err := jobs.db.Exec(`UPDATE recipient_lists SET mcp_changed_at = ? WHERE id = ?`, at, list); err != nil {
			t.Fatal(err)
		}
	}
	setReview := func(at string) {
		t.Helper()
		if _, err := jobs.db.Exec(`UPDATE recipient_lists SET reviewed_at = ?, reviewed_by = 'p@example.org' WHERE id = ?`, at, list); err != nil {
			t.Fatal(err)
		}
	}

	if r := guardReason(t, jobs, c, list); r != 0 {
		t.Fatalf("no MCP changes: %d", r)
	}
	// text forms that differ the way a Go time with a zone and CURRENT_TIMESTAMP do
	setMCP("2026-01-01 12:00:00+05:00") // 07:00 UTC
	if r := guardReason(t, jobs, c, list); r != LaunchListFromMCP {
		t.Fatalf("before the review: %d", r)
	}
	if need, _ := rec.NeedsReview(list); !need {
		t.Error("NeedsReview is false before the review")
	}
	// 09:00 UTC is later than 07:00 UTC though "09:00" sorts before "12:00" as text
	setReview("2026-01-01 09:00:00+00:00")
	if r := guardReason(t, jobs, c, list); r != 0 {
		t.Fatalf("after the review: %d", r)
	}
	setMCP("2026-01-01 05:00:00-07:00") // 12:00 UTC
	if r := guardReason(t, jobs, c, list); r != LaunchListFromMCP {
		t.Fatalf("MCP change after the review: %d", r)
	}
	setReview("2026-01-01 13:00:00+00:00")
	if r := guardReason(t, jobs, c, list); r != 0 {
		t.Fatalf("second review: %d", r)
	}
	setMCP("2026-01-01 13:00:01") // CURRENT_TIMESTAMP form
	if r := guardReason(t, jobs, c, list); r != LaunchListFromMCP {
		t.Fatalf("CURRENT_TIMESTAMP form: %d", r)
	}
}

// The mark is written with the data, by the MCP paths only.
func TestMCPPathsMarkTheListWithTheData(t *testing.T) {
	jobs, c, list := launchFixture(t)
	rec := NewRecipientRepository(jobs.db)
	marked := func(id string) bool {
		t.Helper()
		var n int
		if err := jobs.db.QueryRow(`SELECT COUNT(*) FROM recipient_lists WHERE id = ? AND mcp_changed_at IS NOT NULL`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	clear := func() {
		if _, err := jobs.db.Exec(`UPDATE recipient_lists SET mcp_changed_at = NULL, reviewed_at = NULL`); err != nil {
			t.Fatal(err)
		}
	}
	// no audit entry anywhere in this test: the mark does not depend on it
	items := []RecipientUpsert{{Email: "new@example.org"}}

	if _, err := rec.UpsertRecipients(list, items, false); err != nil || marked(list) {
		t.Fatalf("an API change marked the list: %v", err) // API keys do not mark
	}
	if r := guardReason(t, jobs, c, list); r != 0 {
		t.Fatalf("API change blocks the pilot: %d", r)
	}
	if _, err := rec.UpsertRecipientsMarked(list, []RecipientUpsert{{Email: "b@example.org"}}, false, 0, true); err != nil || !marked(list) {
		t.Fatalf("add: marked=%v err=%v", marked(list), err)
	}
	if r := guardReason(t, jobs, c, list); r != LaunchListFromMCP {
		t.Fatalf("after add: %d", r)
	}
	clear()
	if _, err := rec.ImportCSVWith(list, strings.NewReader("email\nc@example.org\n"), ImportOptions{Strict: true, MarkMCP: true}); err != nil || !marked(list) {
		t.Fatalf("import: marked=%v err=%v", marked(list), err)
	}
	clear()
	if _, err := rec.ImportCSV(list, strings.NewReader("email\nd@example.org\n")); err != nil || marked(list) {
		t.Fatalf("panel import marked the list: %v", err)
	}
	l := &models.RecipientList{Name: "n", SourceType: "manual"}
	if err := rec.CreateListFromMCP(l, "u1"); err != nil || !marked(l.ID) {
		t.Fatalf("create: %v", err)
	}
	l2 := &models.RecipientList{Name: "n", SourceType: "manual"}
	if err := rec.CreateList(l2); err != nil || marked(l2.ID) {
		t.Fatalf("panel create: %v", err)
	}
}

// A long import marks the list before its first batch is committed, so a pilot
// cannot slip in between the batches.
func TestImportMarksEveryBatch(t *testing.T) {
	jobs, _, list := launchFixture(t)
	rec := NewRecipientRepository(jobs.db)
	var b strings.Builder
	b.WriteString("email\n")
	for i := 0; i < importBatchSize+5; i++ {
		b.WriteString("u" + strings.Repeat("x", i%7) + time.Duration(i).String() + "@example.org\n")
	}
	if _, err := rec.ImportCSVWith(list, strings.NewReader(b.String()), ImportOptions{Strict: true, MarkMCP: true}); err != nil {
		t.Fatal(err)
	}
	l, _ := rec.GetListByID(list)
	if l.MCPChangedAt == nil {
		t.Fatal("not marked")
	}
}

func TestMarkReviewedThenMCPChange(t *testing.T) {
	jobs, c, list := launchFixture(t)
	rec := NewRecipientRepository(jobs.db)
	if _, err := rec.UpsertRecipientsMarked(list, []RecipientUpsert{{Email: "b@example.org"}}, false, 0, true); err != nil {
		t.Fatal(err)
	}
	if r := guardReason(t, jobs, c, list); r != LaunchListFromMCP {
		t.Fatalf("before: %d", r)
	}
	if err := rec.MarkReviewed(list, "p@example.org", tokenOf(t, rec, list)); err != nil {
		t.Fatal(err)
	}
	if r := guardReason(t, jobs, c, list); r != 0 {
		t.Fatalf("after review: %d", r)
	}
	l, _ := rec.GetListByID(list)
	if l.ReviewedAt == nil || l.ReviewedBy != "p@example.org" || NeedsReviewOf(l) {
		t.Errorf("list: %+v", l)
	}
	stale := tokenOf(t, rec, list)
	if _, err := rec.UpsertRecipientsMarked(list, []RecipientUpsert{{Email: "c@example.org"}}, false, 0, true); err != nil {
		t.Fatal(err)
	}
	if r := guardReason(t, jobs, c, list); r != LaunchListFromMCP {
		t.Fatalf("after a newer MCP change: %d", r)
	}
	// the page was opened before that change: the review is refused and nothing is recorded
	before, _ := rec.GetListByID(list)
	if err := rec.MarkReviewed(list, "q@example.org", stale); err != ErrListChangedSinceOpened {
		t.Fatalf("stale review: %v", err)
	}
	after, _ := rec.GetListByID(list)
	if after.ReviewedBy != "p@example.org" || !after.ReviewedAt.Equal(*before.ReviewedAt) {
		t.Errorf("a refused review changed the list: %+v", after)
	}
	if err := rec.MarkReviewed("nope", "p", "0"); err != ErrListNotFound {
		t.Errorf("unknown list: %v", err)
	}
}

func TestImportCSVChecksAddresses(t *testing.T) {
	db := setupTestDB(t)
	if _, err := db.Exec(`INSERT INTO recipient_lists (id, name, description, source_type) VALUES ('l1', 'l', '', 'manual')`); err != nil {
		t.Fatal(err)
	}
	repo := NewRecipientRepository(db)
	// a quoted field with a line break pushes the later lines down
	file := "email,name\nivan,A\nivan@mail,B\n\"Ivan\n<ivan@mail.ru>\",C\nok@example.org,D\n,E\nbad name@example.org,F\n"
	res, err := repo.ImportCSV("l1", strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 6 || res.Imported != 1 || res.Skipped != 5 || len(res.Errors) != 4 {
		t.Fatalf("result: %+v", res)
	}
	for i, want := range []string{"line 2 (ivan)", "line 3 (ivan@mail)", "line 4 (Ivan\n<ivan@mail.ru>)", "line 8 (bad name@example.org)"} {
		if !strings.HasPrefix(res.Errors[i], want) {
			t.Errorf("error %d = %q, want prefix %q", i, res.Errors[i], want)
		}
	}
	// other fields stay permissive: a variable column with an odd name is kept
	res, err = repo.ImportCSV("l1", strings.NewReader("email,my col\nz@example.org,1\n"))
	if err != nil || res.Imported != 1 || len(res.Errors) != 0 {
		t.Errorf("permissive: %+v %v", res, err)
	}
}

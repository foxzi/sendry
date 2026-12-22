package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/foxzi/sendry/internal/web/config"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// writeMTA lists queue message q1 and DLQ message d1 and records every call
// that changes something.
type writeMTA struct {
	mu    sync.Mutex
	calls []string
	srv   *httptest.Server
	// failWrites makes changing calls answer 500
	failWrites bool
}

func newWriteMTA(t *testing.T) *writeMTA {
	t.Helper()
	w := &writeMTA{}
	mk := func(id, status string) map[string]any {
		return map[string]any{
			"id": id, "from": "news@example.com", "to": []string{"john.doe@gmail.com"},
			"subject": "Hello john.doe@gmail.com", "status": status, "created_at": time.Now(),
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/queue", func(rw http.ResponseWriter, r *http.Request) {
		json.NewEncoder(rw).Encode(map[string]any{"stats": map[string]int{"pending": 1}, "messages": []any{
			mk("q1", "pending"), mk("q-def", "deferred"), mk("q-failed", "failed"), mk("q-send", "sending"), mk("q-done", "delivered"),
		}})
	})
	mux.HandleFunc("GET /api/v1/dlq", func(rw http.ResponseWriter, r *http.Request) {
		json.NewEncoder(rw).Encode(map[string]any{"stats": map[string]int{"total": 1}, "messages": []any{mk("d1", "failed")}})
	})
	mux.HandleFunc("/", func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		w.calls = append(w.calls, r.Method+" "+r.URL.Path)
		fail := w.failWrites
		w.mu.Unlock()
		if fail {
			rw.WriteHeader(http.StatusInternalServerError)
			return
		}
		rw.WriteHeader(http.StatusOK)
		rw.Write([]byte(`{}`))
	})
	w.srv = httptest.NewServer(mux)
	t.Cleanup(w.srv.Close)
	return w
}

func (w *writeMTA) recorded() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

func withWriteMTA(w *writeMTA) func(*Server) {
	return func(s *Server) {
		s.WithSendry(sendry.NewManager([]config.SendryServer{{Name: "mx1", BaseURL: w.srv.URL}, {Name: "mx2", BaseURL: w.srv.URL}}))
	}
}

func TestInfraWriteToolsNeedPermission(t *testing.T) {
	w := newWriteMTA(t)
	d, srv := setupWith(t, withWriteMTA(w))
	names := []string{"retry_dlq_message", "delete_dlq_message", "delete_queue_message"}
	without := listToolNames(t, connect(t, srv.URL, issue(t, d, models.MCPPermInfra).Token))
	for _, n := range names {
		if slices.Contains(without, n) {
			t.Errorf("%s exposed with infra only", n)
		}
	}
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfraWrite).Token)
	with := listToolNames(t, cs)
	for _, n := range names {
		if !slices.Contains(with, n) {
			t.Errorf("%s missing with infra_write", n)
		}
	}
	res, _ := cs.ListTools(t.Context(), nil)
	for _, tl := range res.Tools {
		switch tl.Name {
		case "delete_dlq_message", "delete_queue_message":
			if tl.Annotations.DestructiveHint == nil || !*tl.Annotations.DestructiveHint {
				t.Errorf("%s is not destructive", tl.Name)
			}
		case "retry_dlq_message":
			if tl.Annotations.DestructiveHint != nil && *tl.Annotations.DestructiveHint {
				t.Errorf("%s should not be destructive", tl.Name)
			}
		}
		if strings.HasSuffix(tl.Name, "_message") && !strings.Contains(tl.Description, "untrusted") {
			t.Errorf("%s: description does not warn about untrusted data", tl.Name)
		}
	}
}

func TestNoPurgeToolExists(t *testing.T) {
	s := &Server{}
	var all []string
	for _, d := range models.MCPPermissions {
		all = append(all, d.Key)
	}
	for _, n := range s.ToolNames(all) {
		if strings.Contains(n, "purge") || strings.Contains(n, "clear") || strings.Contains(n, "empty") || strings.HasSuffix(n, "_all") {
			t.Errorf("tool %s looks like a bulk action", n)
		}
	}
	got := []string{}
	for _, n := range s.ToolNames([]string{models.MCPPermInfraWrite}) {
		got = append(got, n)
	}
	slices.Sort(got)
	if want := []string{"delete_dlq_message", "delete_queue_message", "retry_dlq_message"}; !slices.Equal(got, want) {
		t.Errorf("infra_write tools: %v", got)
	}
}

func TestInfraWriteActsOnOneListedMessage(t *testing.T) {
	w := newWriteMTA(t)
	d, srv := setupWith(t, withWriteMTA(w))
	plain := connect(t, srv.URL, issue(t, d, models.MCPPermInfraWrite).Token)
	full := connect(t, srv.URL, issue(t, d, models.MCPPermInfraWrite, models.MCPPermPII).Token)

	var out mtaActionOut
	decode(t, call(t, plain, "retry_dlq_message", map[string]any{"server": "mx1", "message_id": "d1"}), &out)
	if out.Message.ID != "d1" || out.Server != "mx1" || out.Action != "retry_dlq" {
		t.Errorf("retry: %+v", out)
	}
	raw := call(t, plain, "delete_queue_message", map[string]any{"server": "mx2", "message_id": "q1"})
	if strings.Contains(raw, "john.doe") || strings.Contains(raw, "news@") || !strings.Contains(raw, "@gmail.com") {
		t.Errorf("addresses without pii: %s", raw)
	}
	raw = call(t, full, "delete_dlq_message", map[string]any{"server": "mx1", "message_id": "d1"})
	if !strings.Contains(raw, "john.doe@gmail.com") {
		t.Errorf("with pii: %s", raw)
	}
	want := []string{"POST /api/v1/dlq/d1/retry", "DELETE /api/v1/queue/q1", "DELETE /api/v1/dlq/d1"}
	if got := w.recorded(); !slices.Equal(got, want) {
		t.Errorf("MTA calls: %v, want %v", got, want)
	}

	// audited with source mcp, domains only
	var n int
	for _, a := range auditRows(t, d) {
		if a.EntityType != "mta_message" {
			continue
		}
		n++
		if !strings.Contains(a.Details, `"source":"mcp"`) || strings.Contains(a.Details, "john.doe") || strings.Contains(a.Details, "news@") || !strings.Contains(a.Details, `"server"`) {
			t.Errorf("audit details: %s", a.Details)
		}
	}
	if n != 3 {
		t.Errorf("audit rows: %d", n)
	}
}

func TestDeleteQueueMessageOnlyPendingOrDeferred(t *testing.T) {
	w := newWriteMTA(t)
	d, srv := setupWith(t, withWriteMTA(w))
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfraWrite).Token)
	for id, want := range map[string]string{
		"q-failed": "dead letter queue", "q-send": "being delivered", "q-done": "already delivered",
	} {
		if msg := callErr(t, cs, "delete_queue_message", map[string]any{"server": "mx1", "message_id": id}); !strings.Contains(msg, want) {
			t.Errorf("%s: %s", id, msg)
		}
	}
	if got := w.recorded(); len(got) != 0 {
		t.Fatalf("the MTA was changed: %v", got)
	}
	call(t, cs, "delete_queue_message", map[string]any{"server": "mx1", "message_id": "q-def"})
	if got := w.recorded(); !slices.Equal(got, []string{"DELETE /api/v1/queue/q-def"}) {
		t.Errorf("calls: %v", got)
	}
}

func TestInfraWriteAuditsAFailedAttempt(t *testing.T) {
	w := newWriteMTA(t)
	w.failWrites = true
	d, srv := setupWith(t, withWriteMTA(w))
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfraWrite).Token)
	callErr(t, cs, "delete_dlq_message", map[string]any{"server": "mx1", "message_id": "d1"})
	var found bool
	for _, a := range auditRows(t, d) {
		if a.EntityType == "mta_message" && strings.Contains(a.Details, `"outcome":"error"`) && strings.Contains(a.Details, `"source":"mcp"`) {
			found = true
		}
	}
	if !found {
		t.Errorf("no audit row of the failed attempt: %+v", auditRows(t, d))
	}
}

func TestInfraWriteRefusesUnknownMessageAndServer(t *testing.T) {
	w := newWriteMTA(t)
	d, srv := setupWith(t, withWriteMTA(w))
	cs := connect(t, srv.URL, issue(t, d, models.MCPPermInfraWrite).Token)
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"delete_queue_message", map[string]any{"server": "mx1", "message_id": "nope"}, "is not in the queue"},
		{"delete_dlq_message", map[string]any{"server": "mx1", "message_id": "q1"}, "is not in the dead letter queue"},
		{"retry_dlq_message", map[string]any{"server": "mx1", "message_id": "q1"}, "is not in the dead letter queue"},
		{"delete_queue_message", map[string]any{"server": "mx1", "message_id": "d1"}, "is not in the queue"},
		{"delete_queue_message", map[string]any{"server": "mx9", "message_id": "q1"}, "not found; configured: mx1, mx2"},
		{"delete_queue_message", map[string]any{"server": " ", "message_id": "q1"}, "server is required"},
		{"delete_queue_message", map[string]any{"server": "mx1", "message_id": " "}, "message_id is required"},
		{"delete_queue_message", map[string]any{"server": "mx1", "message_id": "../dlq/d1"}, "message_id is required"},
		{"delete_queue_message", map[string]any{"server": "mx1", "message_id": ""}, "message_id is required"},
	} {
		if msg := callErr(t, cs, c.tool, c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s %v: %s", c.tool, c.args, msg)
		}
	}
	if got := w.recorded(); len(got) != 0 {
		t.Errorf("the MTA was changed: %v", got)
	}
	if rows := auditRows(t, d); len(rows) != 0 {
		t.Errorf("refusals were audited as actions: %+v", rows)
	}
}

func TestEmailMaskingCoversUnicodeAndDotlessHosts(t *testing.T) {
	for in, want := range map[string]string{
		"mail john.doe@gmail.com now":     "mail <address> now",
		"user@localhost failed":           "<address> failed",
		"to user@mailhost.":               "to <address>.",
		"пользователь@пример.рф bounced":  "<address> bounced",
		"jürgen.müller@bücher.example ok": "<address> ok",
		"用户@例子.广告 ok":                     "<address> ok",
		"a+tag@xn--80ak6aa92e.com":        "<address>",
		"a@b.c, d@e.fg":                   "<address>, <address>",
		"no address here, 5 @ 6":          "no address here, 5 @ 6",
	} {
		if got := emailRe.ReplaceAllString(in, "<address>"); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
}

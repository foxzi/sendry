package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"sync"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// QueueOverview shows combined queue and DLQ from all servers
func (h *Handlers) QueueOverview(w http.ResponseWriter, r *http.Request) {
	servers := h.sendry.GetServers()

	type serverStats struct {
		Name      string
		QueueSize int
		DLQSize   int
		Error     string
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	stats := make([]serverStats, 0, len(servers))
	queueMessages := make([]map[string]any, 0)
	dlqMessages := make([]map[string]any, 0)
	totalQueue := 0
	totalDLQ := 0

	for _, srv := range servers {
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			client, err := h.sendry.GetClient(name)
			if err != nil {
				mu.Lock()
				stats = append(stats, serverStats{Name: name, Error: err.Error()})
				mu.Unlock()
				return
			}

			st := serverStats{Name: name}

			// Fetch queue
			queue, err := client.GetQueue(r.Context())
			if err != nil {
				st.Error = err.Error()
			} else {
				if queue.Stats != nil {
					st.QueueSize = queue.Stats.Waiting()
				}
				var msgs []map[string]any
				for _, m := range queue.Waiting() {
					msgs = append(msgs, map[string]any{
						"ID":        m.ID,
						"From":      m.From,
						"To":        m.To,
						"Subject":   m.Subject,
						"Status":    m.Status,
						"CreatedAt": m.CreatedAt,
						"Server":    name,
					})
				}
				mu.Lock()
				queueMessages = append(queueMessages, msgs...)
				totalQueue += st.QueueSize
				mu.Unlock()
			}

			// Fetch DLQ
			dlq, err := client.GetDLQ(r.Context())
			if err == nil {
				if dlq.Stats != nil {
					st.DLQSize = dlq.Stats.Total
				}
				var msgs []map[string]any
				for _, m := range dlq.Messages {
					msgs = append(msgs, map[string]any{
						"ID":        m.ID,
						"From":      m.From,
						"To":        m.To,
						"Subject":   m.Subject,
						"Status":    m.Status,
						"CreatedAt": m.CreatedAt,
						"Server":    name,
					})
				}
				mu.Lock()
				dlqMessages = append(dlqMessages, msgs...)
				totalDLQ += st.DLQSize
				mu.Unlock()
			}

			mu.Lock()
			stats = append(stats, st)
			mu.Unlock()
		}(srv.Name)
	}
	wg.Wait()

	// Servers answer in any order
	sortNewestFirst(queueMessages)
	sortNewestFirst(dlqMessages)
	sort.Slice(stats, func(i, j int) bool { return stats[i].Name < stats[j].Name })

	data := map[string]any{
		"Title":         "Queue",
		"Active":        "queue",
		"User":          h.getUserFromContext(r),
		"QueueMessages": queueMessages,
		"DLQMessages":   dlqMessages,
		"TotalQueue":    totalQueue,
		"TotalDLQ":      totalDLQ,
		"Servers":       stats,
	}

	h.render(w, r, "queue_overview", data)
}

// sortNewestFirst orders message rows by the time shown in "Created"
func sortNewestFirst(rows []map[string]any) {
	sort.SliceStable(rows, func(i, j int) bool {
		a, _ := rows[i]["CreatedAt"].(time.Time)
		b, _ := rows[j]["CreatedAt"].(time.Time)
		return a.After(b)
	})
}

// ServerList shows all configured Sendry servers
func (h *Handlers) ServerList(w http.ResponseWriter, r *http.Request) {
	statuses := h.sendry.GetAllStatus(r.Context())
	servers := make([]map[string]any, 0, len(statuses))
	for _, s := range statuses {
		servers = append(servers, map[string]any{
			"Name":      s.Name,
			"BaseURL":   s.BaseURL,
			"Env":       s.Env,
			"Online":    s.Online,
			"Version":   s.Version,
			"QueueSize": s.QueueSize,
			"Error":     s.Error,
			"Addresses": s.Addresses,
		})
	}

	data := map[string]any{
		"Title":   "Servers",
		"Active":  "servers",
		"User":    h.getUserFromContext(r),
		"Servers": servers,
	}

	h.render(w, r, "servers", data)
}

// ServerView shows details of a single server
func (h *Handlers) ServerView(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	status, err := h.sendry.GetServerStatus(r.Context(), name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	server := map[string]any{
		"Name":      status.Name,
		"BaseURL":   status.BaseURL,
		"Env":       status.Env,
		"Online":    status.Online,
		"Version":   status.Version,
		"Uptime":    formatUptime(status.Uptime, time.Now()),
		"Hostname":  status.Hostname,
		"Addresses": status.Addresses,
	}

	// Get queue and DLQ stats
	var queueSize, dlqSize int
	client, err := h.sendry.GetClient(name)
	if err == nil {
		if queue, err := client.GetQueue(r.Context()); err == nil && queue.Stats != nil {
			queueSize = queue.Stats.Waiting()
		}
		if dlq, err := client.GetDLQ(r.Context()); err == nil && dlq.Stats != nil {
			dlqSize = dlq.Stats.Total
		}
	}

	data := map[string]any{
		"Title":  status.Name,
		"Active": "servers",
		"User":   h.getUserFromContext(r),
		"Server": server,
		"Stats": map[string]any{
			"QueueSize": queueSize,
			"DLQSize":   dlqSize,
		},
	}

	// The last DNSBL check of the server's current outgoing address
	if ip := sendry.PublicIPv4(status.Addresses); ip != "" {
		data["CheckIP"] = ip
		if c, err := h.dnsbl.Get(name, ip); err != nil {
			h.logger.Error("failed to load DNSBL check", "error", err, "server", name)
		} else if c != nil {
			data["DNSBLCheckedAt"] = c.CheckedAt
			data["DNSBLError"] = c.Error
			if c.Result != "" {
				var result sendry.IPCheckResult
				if err := json.Unmarshal([]byte(c.Result), &result); err == nil {
					data["DNSBL"] = &result
				}
			}
		}
	}

	h.render(w, r, "server_view", data)
}

// ServerQueue shows the queue for a server
func (h *Handlers) ServerQueue(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	var messages []map[string]any
	var total int

	queue, err := client.GetQueue(r.Context())
	if err == nil {
		for _, m := range queue.Waiting() {
			messages = append(messages, map[string]any{
				"ID":        m.ID,
				"From":      m.From,
				"To":        m.To,
				"Subject":   m.Subject,
				"Status":    m.Status,
				"CreatedAt": m.CreatedAt,
			})
		}
		if queue.Stats != nil {
			total = queue.Stats.Waiting()
		}
	}

	sortNewestFirst(messages)

	data := map[string]any{
		"Title":      name + " - Queue",
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": name,
		"Messages":   messages,
		"Total":      total,
		"Error":      errMsg(err),
	}

	h.render(w, r, "server_queue", data)
}

// ServerDLQ shows the dead letter queue for a server
func (h *Handlers) ServerDLQ(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	var messages []map[string]any
	var total int

	dlq, err := client.GetDLQ(r.Context())
	if err == nil {
		for _, m := range dlq.Messages {
			messages = append(messages, map[string]any{
				"ID":        m.ID,
				"From":      m.From,
				"To":        m.To,
				"Subject":   m.Subject,
				"Status":    m.Status,
				"CreatedAt": m.CreatedAt,
			})
		}
		if dlq.Stats != nil {
			total = dlq.Stats.Total
		}
	}

	sortNewestFirst(messages)

	data := map[string]any{
		"Title":      name + " - Dead letter queue",
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": name,
		"Messages":   messages,
		"Total":      total,
		"Error":      errMsg(err),
	}

	h.render(w, r, "server_dlq", data)
}

// QueueMessageView shows details of a single queue message
func (h *Handlers) QueueMessageView(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	id := r.PathValue("id")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	status, err := client.GetStatus(r.Context(), id)
	if err != nil {
		http.Error(w, "Message not found: "+err.Error(), http.StatusNotFound)
		return
	}

	data := map[string]any{
		"Title":      "Message " + id[:8] + "...",
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": name,
		"Message":    status,
	}

	h.render(w, r, "server_queue_view", data)
}

// QueueMessageDelete deletes a message from queue
func (h *Handlers) QueueMessageDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	id := r.PathValue("id")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	err = client.DeleteFromQueue(r.Context(), id)
	if err != nil {
		h.logger.Error("failed to delete queue message", "server", name, "id", id, "error", err)
	}

	h.logAudit(r, "delete_queue", "mta_message", id, auditOutcome(map[string]any{"server": name, "queue": "queue"}, err))

	http.Redirect(w, r, "/servers/"+name+"/queue", http.StatusSeeOther)
}

// DLQMessageRetry retries a message from DLQ
func (h *Handlers) DLQMessageRetry(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	id := r.PathValue("id")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	err = client.RetryDLQ(r.Context(), id)
	if err != nil {
		h.logger.Error("failed to retry DLQ message", "server", name, "id", id, "error", err)
	}

	h.logAudit(r, "retry_dlq", "mta_message", id, auditOutcome(map[string]any{"server": name, "queue": "dlq"}, err))

	http.Redirect(w, r, "/servers/"+name+"/dlq", http.StatusSeeOther)
}

// DLQMessageDelete deletes a message from DLQ
func (h *Handlers) DLQMessageDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	id := r.PathValue("id")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	err = client.DeleteFromDLQ(r.Context(), id)
	if err != nil {
		h.logger.Error("failed to delete DLQ message", "server", name, "id", id, "error", err)
	}

	h.logAudit(r, "delete_dlq", "mta_message", id, auditOutcome(map[string]any{"server": name, "queue": "dlq"}, err))

	http.Redirect(w, r, "/servers/"+name+"/dlq", http.StatusSeeOther)
}

// QueuePurge deletes all messages from queue
func (h *Handlers) QueuePurge(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	deleted, err := client.PurgeQueue(r.Context())
	if err != nil {
		h.logger.Error("failed to purge queue", "server", name, "error", err)
	} else {
		h.logger.Info("queue purged", "server", name, "deleted", deleted)
	}

	h.logAudit(r, "purge_queue", "server", name, auditOutcome(map[string]any{"deleted": deleted}, err))

	http.Redirect(w, r, "/servers/"+name+"/queue", http.StatusSeeOther)
}

// DLQPurge deletes all messages from DLQ
func (h *Handlers) DLQPurge(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	client, err := h.sendry.GetClient(name)
	if err != nil {
		http.Error(w, "Server not found", http.StatusNotFound)
		return
	}

	deleted, err := client.PurgeDLQ(r.Context())
	if err != nil {
		h.logger.Error("failed to purge DLQ", "server", name, "error", err)
	} else {
		h.logger.Info("DLQ purged", "server", name, "deleted", deleted)
	}

	h.logAudit(r, "purge_dlq", "server", name, auditOutcome(map[string]any{"deleted": deleted}, err))

	http.Redirect(w, r, "/servers/"+name+"/dlq", http.StatusSeeOther)
}

// ServerSandbox provides sandbox testing interface
func (h *Handlers) ServerSandbox(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")

	// Get all servers for selection
	servers := h.getServersStatus()

	data := map[string]any{
		"Title":      "Send Test Email",
		"Active":     "servers",
		"User":       h.getUserFromContext(r),
		"ServerName": name,
		"Servers":    servers,
	}

	if r.Method == http.MethodPost {
		if err := r.ParseForm(); err != nil {
			data["Error"] = "Invalid form data"
			h.render(w, r, "server_sandbox", data)
			return
		}

		// Use selected server from form, fallback to URL param
		selectedServer := r.FormValue("server")
		if selectedServer == "" {
			selectedServer = name
		}
		data["ServerName"] = selectedServer

		client, err := h.sendry.GetClient(selectedServer)
		if err != nil {
			data["Error"] = "Server not found: " + selectedServer
			h.render(w, r, "server_sandbox", data)
			return
		}

		req := &sendry.SendRequest{
			From:    r.FormValue("from"),
			To:      []string{r.FormValue("to")},
			Subject: r.FormValue("subject"),
		}

		if r.FormValue("html") == "1" {
			req.HTML = r.FormValue("body")
		} else {
			req.Body = r.FormValue("body")
		}

		resp, err := h.sendTest(r, client, selectedServer, "", req)
		if err != nil {
			data["Error"] = err.Error()
		} else {
			data["Success"] = "Email queued on " + selectedServer + " with ID: " + resp.ID
		}
	} else {
		// Verify server exists for GET
		if _, err := h.sendry.GetClient(name); err != nil {
			http.Error(w, "Server not found", http.StatusNotFound)
			return
		}
	}

	h.render(w, r, "server_sandbox", data)
}

func errMsg(err error) string {
	if err != nil {
		return err.Error()
	}
	return ""
}

// ServerDNSBLCheck checks the server's outgoing IPv4 in DNSBL, keeps the
// result (or the error) with the time and goes back to the server page
func (h *Handlers) ServerDNSBLCheck(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	status, err := h.sendry.GetServerStatus(r.Context(), name)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}
	ip := sendry.PublicIPv4(status.Addresses)
	if ip == "" {
		h.error(w, r, http.StatusBadRequest, "The server has no public IPv4 address to check")
		return
	}
	client, err := h.sendry.GetClient(name)
	if err != nil {
		h.error(w, r, http.StatusNotFound, "Server not found")
		return
	}

	check := &models.DNSBLCheck{ServerName: name, IP: ip, CheckedAt: time.Now()}
	if result, err := client.CheckIP(r.Context(), ip); err != nil {
		h.logger.Error("failed to check IP", "error", err, "ip", ip)
		check.Error = err.Error()
	} else if raw, err := json.Marshal(result); err == nil {
		check.Result = string(raw)
	}
	if err := h.dnsbl.Save(check); err != nil {
		h.logger.Error("failed to save DNSBL check", "error", err, "server", name)
		h.error(w, r, http.StatusInternalServerError, "Failed to save the check")
		return
	}
	http.Redirect(w, r, "/servers/"+url.PathEscape(name)+"#dnsbl", http.StatusSeeOther)
}

// uptimeView is the server uptime for the page: Key is an i18n key whose
// {d}, {h}, {m} are filled from Args, Text the English fallback, Since the
// start time. Zero value when the MTA sent something unparseable.
type uptimeView struct {
	Key   string
	Text  string
	Args  map[string]int
	Since time.Time
}

// formatUptime turns the MTA's Go duration string ("75h3m12.5s") into
// days and hours, hours and minutes or minutes, whichever is the largest
func formatUptime(raw string, now time.Time) uptimeView {
	d, err := time.ParseDuration(raw)
	if err != nil || d < 0 {
		return uptimeView{}
	}
	days := int(d / (24 * time.Hour))
	hours := int(d/time.Hour) % 24
	mins := int(d/time.Minute) % 60
	v := uptimeView{
		Args:  map[string]int{"d": days, "h": hours, "m": mins},
		Since: now.Add(-d),
	}
	switch {
	case days > 0:
		v.Key, v.Text = "infra.uptime_dh", fmt.Sprintf("%d d %d h", days, hours)
	case hours > 0:
		v.Key, v.Text = "infra.uptime_hm", fmt.Sprintf("%d h %d min", hours, mins)
	case mins > 0:
		v.Key, v.Text = "infra.uptime_m", fmt.Sprintf("%d min", mins)
	default:
		v.Key, v.Text = "infra.uptime_lt_minute", "less than a minute"
	}
	return v
}

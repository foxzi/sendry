package mcp

import (
	"context"
	"errors"
	"mime"
	"net"
	"net/mail"
	"strings"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/dnscheck"
	"github.com/foxzi/sendry/internal/web/dnssync"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

const (
	// mtaWindow is how many messages the MTA API returns per queue/DLQ request.
	mtaWindow  = 100
	mtaTimeout = 15 * time.Second
	dnsTimeout = 15 * time.Second
)

func (s *Server) infraTools() []tool {
	return []tool{
		{name: "get_queue", perm: models.MCPPermInfra, add: s.addGetQueue},
		{name: "list_dlq", perm: models.MCPPermInfra, add: s.addListDLQ},
		{name: "list_domains", perm: models.MCPPermRead, add: s.addListDomains},
		{name: "check_domain_dns", perm: models.MCPPermRead, add: s.addCheckDomainDNS},
		{name: "list_recipient_lists", perm: models.MCPPermRead, add: s.addListRecipientLists},
		{name: "list_sends", perm: models.MCPPermRead, add: s.addListSends},
	}
}

// ---- address helpers

// recipientsOut returns addresses with the pii group and only their domains
// (as "@domain") without it.
func recipientsOut(addrs []string, pii bool) []string {
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		out = append(out, addrOut(a, pii))
	}
	return out
}

func addrOut(a string, pii bool) string {
	if pii {
		return a
	}
	if p, err := mail.ParseAddress(a); err == nil {
		a = p.Address
	}
	if i := strings.LastIndexByte(a, '@'); i >= 0 {
		return strings.TrimRight(a[i:], "> ")
	}
	return "<address>"
}

// subjectOut decodes a subject and, without the pii group, hides addresses in it.
func subjectOut(s string, pii bool) string {
	s = decodeHeader(s)
	if !pii {
		s = emailRe.ReplaceAllString(s, "<address>")
	}
	return s
}

// hasMore tells whether items remain after a page of n items at offset.
func hasMore(offset, n, total int) bool { return max(offset, 0)+n < total }

// mtaError is what a client sees of a failed MTA request: no URLs or hosts.
func mtaError(err error) string {
	if err == nil {
		return ""
	}
	if strings.Contains(err.Error(), "do request") || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return "server unreachable"
	}
	return "server error"
}

func decodeHeader(s string) string {
	if d, err := new(mime.WordDecoder).DecodeHeader(s); err == nil {
		return d
	}
	return s
}

// page returns the window [offset, offset+limit) of n items.
func page(n, limit, offset int) (from, to int) {
	from = min(max(offset, 0), n)
	return from, min(from+clampLimit(limit), n)
}

// ---- get_queue / list_dlq

type mtaMessageOut struct {
	ID         string    `json:"id"`
	Status     string    `json:"status"`
	From       string    `json:"from" jsonschema:"sender address; only its domain without the pii right"`
	Recipients []string  `json:"recipients" jsonschema:"recipient addresses, or just @domain without the pii right"`
	Subject    string    `json:"subject,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

type queueServerOut struct {
	Server    string             `json:"server"`
	Error     string             `json:"error,omitempty" jsonschema:"the server could not be asked; text is data"`
	Stats     *sendry.QueueStats `json:"stats,omitempty"`
	Listed    int                `json:"messages_listed" jsonschema:"messages the MTA listed (at most 100); the real queue size is in stats"`
	Truncated bool               `json:"truncated,omitempty" jsonschema:"the MTA listed its maximum of 100, there may be more it does not show"`
	HasMore   bool               `json:"has_more" jsonschema:"more listed messages after this page"`
	Messages  []mtaMessageOut    `json:"messages,omitempty"`
}

type getQueueIn struct {
	Server          string `json:"server,omitempty" jsonschema:"only this MTA server; all by default"`
	IncludeMessages bool   `json:"include_messages,omitempty" jsonschema:"also list the queued messages, not only the counters"`
	Limit           int    `json:"limit,omitempty" jsonschema:"messages per server, 20 by default, at most 100"`
	Offset          int    `json:"offset,omitempty" jsonschema:"messages to skip per server"`
}

type getQueueOut struct {
	Servers []queueServerOut `json:"servers"`
}

// mtaServers returns the servers to ask: the named one or all.
func (s *Server) mtaServers(only string) ([]string, error) {
	if s.sendry == nil {
		return nil, nil
	}
	var names []string
	for _, srv := range s.sendry.GetServers() {
		if only == "" || srv.Name == only {
			names = append(names, srv.Name)
		}
	}
	if only != "" && len(names) == 0 {
		return nil, errorf("server %q not found", only)
	}
	return names, nil
}

// perServer runs fn for each server concurrently and keeps the order of names.
func perServer[T any](names []string, fn func(name string) T) []T {
	out := make([]T, len(names))
	var wg sync.WaitGroup
	for i, n := range names {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = fn(n)
		}()
	}
	wg.Wait()
	return out
}

func mtaMessages(list []*sendry.MessageSummary, pii bool, limit, offset int) []mtaMessageOut {
	from, to := page(len(list), limit, offset)
	out := make([]mtaMessageOut, 0, to-from)
	for _, m := range list[from:to] {
		out = append(out, mtaMessageOut{
			ID: m.ID, Status: m.Status, From: addrOut(m.From, pii), Recipients: recipientsOut(m.To, pii),
			Subject: subjectOut(m.Subject, pii), CreatedAt: m.CreatedAt,
		})
	}
	return out
}

func (s *Server) addGetQueue(srv *sdk.Server, auth *models.MCPAuth) {
	pii := auth.Can(models.MCPPermPII)
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "get_queue",
		Description: "Show the outgoing queue of the MTA servers: counters by status (pending, sending, deferred, delivered, failed, total) and, on request, the queued messages. The MTA lists only its first 100 messages per server; when truncated is true, more exist that cannot be seen here.",
		Annotations: readOnly("MTA queue"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in getQueueIn) (*sdk.CallToolResult, getQueueOut, error) {
		names, err := s.mtaServers(in.Server)
		if err != nil {
			return nil, getQueueOut{}, err
		}
		servers := perServer(names, func(name string) queueServerOut {
			o := queueServerOut{Server: name}
			c, err := s.sendry.GetClient(name)
			if err != nil {
				s.logger.Warn("MCP queue client unavailable", "server", name, "error", err)
				o.Error = "server unreachable"
				return o
			}
			ctx, cancel := context.WithTimeout(ctx, mtaTimeout)
			defer cancel()
			q, err := c.GetQueue(ctx)
			if err != nil {
				s.logger.Warn("MCP queue request failed", "server", name, "error", err)
				o.Error = mtaError(err)
				return o
			}
			o.Stats, o.Listed = q.Stats, len(q.Messages)
			o.Truncated = len(q.Messages) >= mtaWindow
			if in.IncludeMessages {
				o.Messages = mtaMessages(q.Messages, pii, in.Limit, in.Offset)
				o.HasMore = hasMore(in.Offset, len(o.Messages), len(q.Messages))
			}
			return o
		})
		return nil, getQueueOut{Servers: servers}, nil
	})
}

type listDLQIn struct {
	Server string `json:"server,omitempty" jsonschema:"only this MTA server; all by default"`
	Limit  int    `json:"limit,omitempty" jsonschema:"entries per server, 20 by default, at most 100"`
	Offset int    `json:"offset,omitempty" jsonschema:"entries to skip per server"`
}

type dlqServerOut struct {
	Server    string          `json:"server"`
	Error     string          `json:"error,omitempty"`
	Total     int             `json:"total" jsonschema:"entries in the DLQ of the server"`
	Listed    int             `json:"messages_listed" jsonschema:"entries the MTA listed (at most 100)"`
	Truncated bool            `json:"truncated,omitempty" jsonschema:"the DLQ has entries beyond the 100 the MTA lists; they are not visible"`
	HasMore   bool            `json:"has_more" jsonschema:"more visible entries after this page"`
	Messages  []mtaMessageOut `json:"messages"`
}

type listDLQOut struct {
	Servers []dlqServerOut `json:"servers"`
}

func (s *Server) addListDLQ(srv *sdk.Server, auth *models.MCPAuth) {
	pii := auth.Can(models.MCPPermPII)
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "list_dlq",
		Description: "List the dead letter queue (messages the MTA gave up delivering) of each server. The MTA API gives the status only; the delivery error text is not available there. The MTA lists only the first 100 entries per server; when truncated is true, the rest cannot be seen here.",
		Annotations: readOnly("Dead letter queue"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in listDLQIn) (*sdk.CallToolResult, listDLQOut, error) {
		names, err := s.mtaServers(in.Server)
		if err != nil {
			return nil, listDLQOut{}, err
		}
		servers := perServer(names, func(name string) dlqServerOut {
			o := dlqServerOut{Server: name, Messages: []mtaMessageOut{}}
			c, err := s.sendry.GetClient(name)
			if err != nil {
				s.logger.Warn("MCP DLQ client unavailable", "server", name, "error", err)
				o.Error = "server unreachable"
				return o
			}
			ctx, cancel := context.WithTimeout(ctx, mtaTimeout)
			defer cancel()
			d, err := c.GetDLQ(ctx)
			if err != nil {
				s.logger.Warn("MCP DLQ request failed", "server", name, "error", err)
				o.Error = mtaError(err)
				return o
			}
			o.Listed = len(d.Messages)
			o.Total = o.Listed
			if d.Stats != nil {
				o.Total = d.Stats.Total
			}
			o.Truncated = o.Total > o.Listed || o.Listed >= mtaWindow && d.Stats == nil
			o.Messages = mtaMessages(d.Messages, pii, in.Limit, in.Offset)
			o.HasMore = hasMore(in.Offset, len(o.Messages), o.Listed)
			return o
		})
		return nil, listDLQOut{Servers: servers}, nil
	})
}

// ---- list_domains

type listDomainsIn struct {
	Search string `json:"search,omitempty" jsonschema:"part of the domain name"`
	Mode   string `json:"mode,omitempty" jsonschema:"only domains in this mode"`
	Limit  int    `json:"limit,omitempty" jsonschema:"how many domains to return, 20 by default, at most 100"`
	Offset int    `json:"offset,omitempty" jsonschema:"how many domains to skip, for paging"`
}

var listDomainsSchema = enumSchema[listDomainsIn](map[string][]string{
	"mode": {"production", "sandbox", "redirect", "bcc"},
})

type domainOut struct {
	Domain       string    `json:"domain"`
	Mode         string    `json:"mode"`
	DKIMEnabled  bool      `json:"dkim_enabled"`
	DKIMSelector string    `json:"dkim_selector,omitempty"`
	Servers      int       `json:"deployed_on_servers" jsonschema:"on how many MTA servers the domain is deployed"`
	Outdated     int       `json:"outdated_on_servers" jsonschema:"servers where the deployed config differs from the panel's"`
	CreatedAt    time.Time `json:"created_at"`
}

type listDomainsOut struct {
	Domains []domainOut `json:"domains"`
	HasMore bool        `json:"has_more"`
}

func (s *Server) addListDomains(srv *sdk.Server, _ *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "list_domains",
		InputSchema: listDomainsSchema,
		Description: "List the sender domains managed in the panel with their mode, DKIM setting and deployment state on the MTA servers.",
		Annotations: readOnly("List domains"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in listDomainsIn) (*sdk.CallToolResult, listDomainsOut, error) {
		limit := clampLimit(in.Limit)
		list, err := s.domains.List(models.DomainFilter{Search: in.Search, Mode: in.Mode, Limit: limit + 1, Offset: max(in.Offset, 0)})
		if err != nil {
			return nil, listDomainsOut{}, s.internal("list domains", err)
		}
		out := listDomainsOut{Domains: make([]domainOut, 0, len(list)), HasMore: len(list) > limit}
		for _, d := range list[:min(len(list), limit)] {
			out.Domains = append(out.Domains, domainOut{
				Domain: d.Domain, Mode: d.Mode, DKIMEnabled: d.DKIMEnabled, DKIMSelector: d.DKIMSelector,
				Servers: d.DeploymentCount, Outdated: d.OutdatedCount, CreatedAt: d.CreatedAt,
			})
		}
		return nil, out, nil
	})
}

// ---- check_domain_dns

type checkDNSIn struct {
	Domain string `json:"domain" jsonschema:"a domain from list_domains"`
}

type dnsRecordOut struct {
	Record   string `json:"record" jsonschema:"MX, SPF, DKIM, DMARC, MTA-STS"`
	Status   string `json:"status" jsonschema:"ok, warning, error or not_found"`
	Message  string `json:"message,omitempty"`
	Actual   string `json:"actual,omitempty" jsonschema:"what the DNS has now"`
	Expected string `json:"expected,omitempty" jsonschema:"the value the panel recommends, for SPF, DKIM and DMARC"`
}

type checkDNSOut struct {
	Domain  string           `json:"domain"`
	Records []dnsRecordOut   `json:"records"`
	Summary dnscheck.Summary `json:"summary"`
}

func (s *Server) addCheckDomainDNS(srv *sdk.Server, _ *models.MCPAuth) {
	lookup := dnssync.TXTLookup(net.DefaultResolver.LookupTXT)
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "check_domain_dns",
		Description: "Check the mail DNS records (MX, SPF, DKIM, DMARC, MTA-STS) of a panel domain and compare SPF, DKIM and DMARC with the values the panel recommends. Queries public DNS, takes a few seconds.",
		Annotations: &sdk.ToolAnnotations{Title: "Check domain DNS", ReadOnlyHint: true, OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in checkDNSIn) (*sdk.CallToolResult, checkDNSOut, error) {
		name := strings.ToLower(strings.TrimSpace(in.Domain))
		dom, err := s.domains.GetByDomain(name)
		if err != nil {
			return nil, checkDNSOut{}, s.internal("get domain", err)
		}
		if dom == nil {
			return nil, checkDNSOut{}, errorf("domain %q is not managed in the panel (see list_domains)", in.Domain)
		}
		if dom.DKIMKeyID != "" {
			if dom.DKIMKey, err = s.dkim.GetByID(dom.DKIMKeyID); err != nil {
				return nil, checkDNSOut{}, s.internal("get DKIM key", err)
			}
		}
		vars, err := s.settings.GetGlobalVariablesMap()
		if err != nil {
			return nil, checkDNSOut{}, s.internal("global variables", err)
		}
		selector := dom.DKIMSelector
		if selector == "" {
			selector = "mail"
		}
		ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
		defer cancel()
		res, err := dnscheck.CheckDomain(ctx, dom.Domain, dnscheck.CheckOptions{Selector: selector})
		if err != nil {
			return nil, checkDNSOut{}, errorf("DNS check failed: %v", err)
		}
		spfInclude := strings.TrimSpace(vars["spf_include"])
		recommended := dnssync.BuildRecommended(dom, spfInclude)
		if s.sendry != nil {
			ips, unknown := s.sendry.OutgoingIPs(ctx)
			recommended = dnssync.WithSPFServers(recommended, spfInclude, ips, len(unknown) == 0)
		}
		return nil, dnsOut(ctx, res, recommended, lookup), nil
	})
}

// dnsOut runs the panel's comparison with the recommended records (the same
// code the domain page uses) and adds only the expected values on top.
func dnsOut(ctx context.Context, res *dnscheck.DomainCheckResult, recommended []dnssync.PlanEntry, lookup dnssync.TXTLookup) checkDNSOut {
	dnssync.CompareWithRecommended(ctx, res, recommended, lookup)
	out := checkDNSOut{Domain: res.Domain, Records: make([]dnsRecordOut, 0, len(res.Results)), Summary: res.Summary}
	for _, r := range res.Results {
		rec := dnsRecordOut{Record: r.Type, Status: r.Status, Message: r.Message, Actual: r.Value}
		for _, e := range recommended {
			if e.Action != dnssync.ActionSkip && e.Name != "" && strings.HasPrefix(r.Type, string(e.Kind)+" ") {
				rec.Expected = e.Expected
				break
			}
		}
		out.Records = append(out.Records, rec)
	}
	return out
}

// ---- list_recipient_lists

type listListsIn struct {
	Search string `json:"search,omitempty" jsonschema:"part of the list name or description"`
	Limit  int    `json:"limit,omitempty" jsonschema:"how many lists to return, 20 by default, at most 100"`
	Offset int    `json:"offset,omitempty" jsonschema:"how many lists to skip, for paging"`
}

type recipientListOut struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Description  string    `json:"description,omitempty"`
	Source       string    `json:"source" jsonschema:"manual, csv or api"`
	Total        int       `json:"total"`
	Active       int       `json:"active" jsonschema:"recipients that get mail; the rest are unsubscribed, bounced, complained or blocked"`
	Inactive     int       `json:"inactive"`
	UpdatedAt    time.Time `json:"updated_at"`
	PilotAllowed bool      `json:"pilot_allowed" jsonschema:"not blocked by the review rule: false while the list was created or changed through MCP and no person has marked it as reviewed in the panel. launch_pilot can still refuse for cooldown, quota or an unfinished launch"`
}

type listListsOut struct {
	Lists   []recipientListOut `json:"lists"`
	Total   int                `json:"total"`
	HasMore bool               `json:"has_more"`
}

func (s *Server) addListRecipientLists(srv *sdk.Server, _ *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "list_recipient_lists",
		Description: "List recipient lists with counters only (total, active, inactive). It returns no addresses: list_recipients does, with the right to see them.",
		Annotations: readOnly("List recipient lists"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in listListsIn) (*sdk.CallToolResult, listListsOut, error) {
		list, total, err := s.recipient.ListLists(models.RecipientListFilter{Search: in.Search, Limit: clampLimit(in.Limit), Offset: max(in.Offset, 0)})
		if err != nil {
			return nil, listListsOut{}, s.internal("list recipient lists", err)
		}
		out := listListsOut{Lists: make([]recipientListOut, 0, len(list)), Total: total, HasMore: hasMore(in.Offset, len(list), total)}
		for _, l := range list {
			out.Lists = append(out.Lists, recipientListOut{
				ID: l.ID, Name: l.Name, Description: l.Description, Source: l.SourceType,
				Total: l.TotalCount, Active: l.ActiveCount, Inactive: l.TotalCount - l.ActiveCount, UpdatedAt: l.UpdatedAt,
				PilotAllowed: !repository.NeedsReviewOf(&l),
			})
		}
		return nil, out, nil
	})
}

// ---- list_sends

type listSendsIn struct {
	Status string `json:"status,omitempty" jsonschema:"only sends in this status"`
	Domain string `json:"domain,omitempty" jsonschema:"only sends from this sender domain"`
	Server string `json:"server,omitempty" jsonschema:"only sends through this MTA server"`
	Kind   string `json:"kind,omitempty" jsonschema:"api (sent through the panel API) or test (test emails)"`
	Limit  int    `json:"limit,omitempty" jsonschema:"how many sends to return, 20 by default, at most 100"`
	Offset int    `json:"offset,omitempty" jsonschema:"how many sends to skip, for paging"`
}

var listSendsSchema = enumSchema[listSendsIn](map[string][]string{
	"status": {models.SendStatusPending, models.SendStatusQueued, models.SendStatusSent, models.SendStatusFailed},
	"kind":   {models.SendKindAPI, models.SendKindTest},
})

type sendOut struct {
	ID         string     `json:"id"`
	CreatedAt  time.Time  `json:"created_at"`
	SentAt     *time.Time `json:"sent_at,omitempty"`
	Status     string     `json:"status"`
	Kind       string     `json:"kind"`
	From       string     `json:"from" jsonschema:"sender; only its domain without the pii right"`
	Recipients []string   `json:"recipients" jsonschema:"addresses with the pii right, otherwise only @domain"`
	Subject    string     `json:"subject,omitempty"`
	Template   string     `json:"template,omitempty"`
	Server     string     `json:"server,omitempty"`
	Opens      int        `json:"open_count"`
	Clicks     int        `json:"click_count"`
	Error      string     `json:"error,omitempty"`
}

type listSendsOut struct {
	Sends   []sendOut `json:"sends"`
	Total   int       `json:"total"`
	HasMore bool      `json:"has_more"`
}

func (s *Server) addListSends(srv *sdk.Server, auth *models.MCPAuth) {
	pii := auth.Can(models.MCPPermPII)
	sdk.AddTool(srv, &sdk.Tool{
		Name:        "list_sends",
		InputSchema: listSendsSchema,
		Description: "List individual emails sent through the panel API and test emails (the panel's Sends page), newest first, with status, opens and clicks. Campaign launches are in list_jobs.",
		Annotations: readOnly("List sends"),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in listSendsIn) (*sdk.CallToolResult, listSendsOut, error) {
		list, total, err := s.sends.List(models.SendFilter{
			Status: in.Status, SenderDomain: in.Domain, ServerName: in.Server, Kind: in.Kind,
			Limit: clampLimit(in.Limit), Offset: max(in.Offset, 0),
		})
		if err != nil {
			return nil, listSendsOut{}, s.internal("list sends", err)
		}
		out := listSendsOut{Sends: make([]sendOut, 0, len(list)), Total: total, HasMore: hasMore(in.Offset, len(list), total)}
		for _, d := range list {
			to := repository.FromJSON(d.ToAddresses)
			out.Sends = append(out.Sends, sendOut{
				ID: d.ID, CreatedAt: d.CreatedAt, SentAt: d.SentAt, Status: d.Status, Kind: d.Kind,
				From: addrOut(d.FromAddress, pii), Recipients: recipientsOut(to, pii), Subject: subjectOut(d.Subject, pii),
				Template: d.TemplateName, Server: d.ServerName, Opens: d.OpenCount, Clicks: d.ClickCount,
				Error: cleanError(d.ErrorMessage, pii),
			})
		}
		return nil, out, nil
	})
}

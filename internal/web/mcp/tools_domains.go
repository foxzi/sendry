package mcp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/foxzi/sendry/internal/dnscheck"
	"github.com/foxzi/sendry/internal/web/audit"
	"github.com/foxzi/sendry/internal/web/dnssync"
	"github.com/foxzi/sendry/internal/web/domainops"
	"github.com/foxzi/sendry/internal/web/drift"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// The domains group. Like in the panel, a domain and a key are edited in the
// panel only, and the servers get them with a deployment. The deployment is
// what changes live mail, so it is the step that needs a confirmation. There
// is no deleting: that stays with people.

func (s *Server) domainTools() []tool {
	return []tool{
		{name: "create_dkim_key", perm: models.MCPPermDomains, add: s.addCreateDKIMKey},
		{name: "create_domain", perm: models.MCPPermDomains, add: s.addCreateDomain},
		{name: "update_domain", perm: models.MCPPermDomains, add: s.addUpdateDomain},
		{name: "deploy_domain", perm: models.MCPPermDomains, add: s.addDeployDomain},
	}
}

const maxDomainAddresses = 20

var domainModes = []string{"production", "sandbox", "redirect", "bcc"}

// panelDomain loads a domain with its DKIM key; a missing one is a user error.
func (s *Server) panelDomain(name string) (*models.Domain, error) {
	d, err := s.domains.GetByDomain(strings.ToLower(strings.TrimSpace(name)))
	if err != nil {
		return nil, s.internal("get domain", err)
	}
	if d == nil {
		shown, _ := capText(name, 100)
		return nil, userErrf("domain %q is not managed in the panel (see list_domains)", shown)
	}
	if d.DKIMKeyID != "" {
		if d.DKIMKey, err = s.dkim.GetByID(d.DKIMKeyID); err != nil {
			return nil, s.internal("get DKIM key", err)
		}
	}
	return d, nil
}

// newDomainName checks a domain name given for a new domain or key.
func newDomainName(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if dnscheck.ValidateDomain(name) != nil || !strings.Contains(name, ".") {
		return "", userErrf("domain must be a full domain name such as example.com (an international one in its xn-- form)")
	}
	return name, nil
}

// ---- create_dkim_key

type createDKIMIn struct {
	Domain   string `json:"domain" jsonschema:"the domain whose mail the key signs, e.g. example.com"`
	Selector string `json:"selector" jsonschema:"name of the key in DNS: letters, digits and hyphens, e.g. mail. Must not be one that another service already uses for the domain"`
}

type createDKIMOut struct {
	Domain    string `json:"domain"`
	Selector  string `json:"selector"`
	DNSName   string `json:"dns_name" jsonschema:"where the public key must be published"`
	DNSRecord string `json:"dns_record" jsonschema:"the public TXT record"`
	Next      string `json:"next"`
}

func (s *Server) addCreateDKIMKey(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "create_dkim_key",
		Description: "Create a DKIM key (RSA 2048) in the panel and return its public DNS record; the private key is never shown. Nothing signs with it until a domain uses it " +
			"(create_domain or update_domain with dkim_selector) and is deployed. Only on the person's request. Keys are deleted only by people, in the panel.",
		Annotations: writeTool("Create DKIM key", false),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in createDKIMIn) (*sdk.CallToolResult, createDKIMOut, error) {
		name, err := newDomainName(in.Domain)
		if err != nil {
			return nil, createDKIMOut{}, err
		}
		selector := strings.ToLower(strings.TrimSpace(in.Selector))
		if selector == "" || dnscheck.ValidateSelector(selector) != nil {
			return nil, createDKIMOut{}, userErrf("selector must be 1 to 63 letters, digits and hyphens, e.g. mail")
		}
		existing, err := s.dkim.GetByDomainSelector(name, selector)
		if err != nil {
			return nil, createDKIMOut{}, s.internal("find DKIM key", err)
		}
		if existing != nil {
			return nil, createDKIMOut{}, userErrf("the panel already has a DKIM key %q for %s (see list_dkim_keys); use it or choose another selector", selector, name)
		}
		key, err := domainops.NewDKIMKey(name, selector)
		if err != nil {
			return nil, createDKIMOut{}, s.internal("generate DKIM key", err)
		}
		if err := s.dkim.Create(key); err != nil {
			return nil, createDKIMOut{}, s.internal("save DKIM key", err)
		}
		dnsName := selector + "._domainkey." + name
		s.auditEntity(ctx, auth, "dkim_key", "create", key.ID, map[string]any{"name": dnsName, "domain": name, "selector": selector})
		return nil, createDKIMOut{Domain: name, Selector: selector, DNSName: dnsName, DNSRecord: key.DNSRecord,
			Next: "Link the key to the domain with dkim_selector and publish its DNS record BEFORE deploying the domain."}, nil
	})
}

// ---- create_domain / update_domain

type domainSettingsIn struct {
	DefaultFrom   *string  `json:"default_from,omitempty" jsonschema:"default sender address; empty clears it"`
	DKIMEnabled   *bool    `json:"dkim_enabled,omitempty" jsonschema:"false turns signing off and unlinks the key"`
	DKIMSelector  *string  `json:"dkim_selector,omitempty" jsonschema:"sign with the panel's DKIM key of this domain with this selector (see list_dkim_keys, create_dkim_key); turns signing on"`
	PerHour       *int     `json:"messages_per_hour,omitempty" jsonschema:"0 is no limit"`
	PerDay        *int     `json:"messages_per_day,omitempty" jsonschema:"0 is no limit"`
	PerRecipients *int     `json:"recipients_per_message,omitempty" jsonschema:"0 is no limit"`
	RedirectTo    []string `json:"redirect_to,omitempty" jsonschema:"mode redirect only, required there: addresses that get all the mail instead of the recipients; replaces the list"`
	BCCTo         []string `json:"bcc_to,omitempty" jsonschema:"mode bcc only, required there: addresses that get a copy of all the mail; replaces the list"`
}

type createDomainIn struct {
	Domain string `json:"domain" jsonschema:"full domain name, e.g. example.com"`
	Mode   string `json:"mode" jsonschema:"production sends for real; sandbox only captures; redirect sends everything to redirect_to; bcc sends and copies to bcc_to"`
	domainSettingsIn
}

type updateDomainIn struct {
	Domain string  `json:"domain" jsonschema:"a domain from list_domains; the name cannot be changed"`
	Mode   *string `json:"mode,omitempty" jsonschema:"production, sandbox, redirect or bcc; leaving redirect or bcc clears its addresses"`
	domainSettingsIn
}

type domainSavedOut struct {
	Domain   string   `json:"domain"`
	Changed  []string `json:"changed" jsonschema:"settings that were set or changed"`
	Outdated []string `json:"servers_with_old_settings" jsonschema:"servers the domain was deployed to: they work with the old settings until deploy_domain"`
	Next     string   `json:"next"`
}

// applySettings puts the given settings into the domain, with the rules of
// the panel form: signing off unlinks the key, addresses belong to their mode.
func (s *Server) applySettings(d *models.Domain, mode *string, in domainSettingsIn) error {
	if mode != nil {
		m := strings.ToLower(strings.TrimSpace(*mode))
		if !slices.Contains(domainModes, m) {
			return userErrf("mode must be one of: %s", strings.Join(domainModes, ", "))
		}
		d.Mode = m
	}
	d.Mode = drift.ModeOrDefault(d.Mode)

	if in.DefaultFrom != nil {
		d.DefaultFrom = strings.TrimSpace(*in.DefaultFrom)
		if d.DefaultFrom != "" {
			if msg := repository.ValidateEmail(d.DefaultFrom); msg != "" {
				return userErrf("default_from: %s", msg)
			}
		}
	}

	switch {
	case in.DKIMEnabled != nil && !*in.DKIMEnabled:
		if in.DKIMSelector != nil && strings.TrimSpace(*in.DKIMSelector) != "" {
			return userErrf("dkim_selector turns signing on, dkim_enabled false turns it off: give one of them")
		}
		d.DKIMEnabled, d.DKIMSelector, d.DKIMKeyID, d.DKIMKey = false, "", "", nil
	case in.DKIMSelector != nil:
		selector := strings.TrimSpace(*in.DKIMSelector)
		if selector == "" {
			return userErrf("dkim_selector is empty; to turn signing off give dkim_enabled false")
		}
		key, err := s.dkim.GetByDomainSelector(d.Domain, selector)
		if err != nil {
			return s.internal("find DKIM key", err)
		}
		if key == nil {
			shown, _ := capText(selector, 63)
			return userErrf("the panel has no DKIM key %q for %s (see list_dkim_keys); make one with create_dkim_key", shown, d.Domain)
		}
		d.DKIMEnabled, d.DKIMSelector, d.DKIMKeyID, d.DKIMKey = true, key.Selector, key.ID, key
	case in.DKIMEnabled != nil && d.DKIMKey == nil:
		return userErrf("give dkim_selector: no DKIM key is linked to the domain")
	}

	for _, l := range []struct {
		name string
		in   *int
		to   *int
	}{{"messages_per_hour", in.PerHour, &d.RateLimitHour}, {"messages_per_day", in.PerDay, &d.RateLimitDay}, {"recipients_per_message", in.PerRecipients, &d.RateLimitRecipients}} {
		if l.in == nil {
			continue
		}
		if *l.in < 0 {
			return userErrf("%s cannot be negative", l.name)
		}
		*l.to = *l.in
	}

	for _, a := range []struct {
		mode, name string
		in         []string
		to         *[]string
	}{{"redirect", "redirect_to", in.RedirectTo, &d.RedirectTo}, {"bcc", "bcc_to", in.BCCTo, &d.BCCTo}} {
		if d.Mode != a.mode {
			if len(a.in) > 0 {
				return userErrf("%s is only for mode %s, the mode is %s", a.name, a.mode, d.Mode)
			}
			*a.to = nil
			continue
		}
		if a.in != nil {
			list, err := domainAddresses(a.name, a.in)
			if err != nil {
				return err
			}
			*a.to = list
		}
		if len(*a.to) == 0 {
			return userErrf("mode %s needs %s", a.mode, a.name)
		}
	}
	return nil
}

func domainAddresses(field string, in []string) ([]string, error) {
	var out []string
	for _, a := range in {
		a = strings.TrimSpace(a)
		if msg := repository.ValidateEmail(a); msg != "" {
			return nil, userErrf("%s: %s", field, msg)
		}
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	if len(out) > maxDomainAddresses {
		return nil, userErrf("%s: at most %d addresses", field, maxDomainAddresses)
	}
	return out, nil
}

func changedFields(c audit.Changes) []string {
	out := make([]string, 0, len(c))
	for f := range c {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

const domainNext = "Saved in the panel only. The servers get it with deploy_domain."

func (s *Server) addCreateDomain(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "create_domain",
		Description: "Add a sender domain to the panel with its settings. Only on the person's request; ask which mode they want. Nothing changes on the mail servers until deploy_domain. " +
			"Domains are deleted only by people, in the panel.",
		Annotations: writeTool("Create domain", false),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in createDomainIn) (*sdk.CallToolResult, domainSavedOut, error) {
		name, err := newDomainName(in.Domain)
		if err != nil {
			return nil, domainSavedOut{}, err
		}
		existing, err := s.domains.GetByDomain(name)
		if err != nil {
			return nil, domainSavedOut{}, s.internal("get domain", err)
		}
		if existing != nil {
			return nil, domainSavedOut{}, userErrf("domain %s is already in the panel; change it with update_domain", name)
		}
		d := &models.Domain{Domain: name}
		if err := s.applySettings(d, &in.Mode, in.domainSettingsIn); err != nil {
			return nil, domainSavedOut{}, err
		}
		if err := s.domains.Create(d); err != nil {
			return nil, domainSavedOut{}, s.internal("create domain", err)
		}
		changes := audit.Domain(&models.Domain{}, d)
		s.auditEntity(ctx, auth, "domain", "create", d.ID, map[string]any{"name": d.Domain, "changes": changes})
		return nil, domainSavedOut{Domain: d.Domain, Changed: changedFields(changes), Outdated: []string{}, Next: domainNext}, nil
	})
}

func (s *Server) addUpdateDomain(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "update_domain",
		Description: "Change settings of a sender domain in the panel; what is not given stays. Only on the person's request. The mail servers keep working with the old settings until deploy_domain. " +
			"See the current settings with get_domain when the token has it.",
		Annotations: writeTool("Update domain", true),
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in updateDomainIn) (*sdk.CallToolResult, domainSavedOut, error) {
		d, err := s.panelDomain(in.Domain)
		if err != nil {
			return nil, domainSavedOut{}, err
		}
		old := *d
		old.Mode = drift.ModeOrDefault(old.Mode)
		if err := s.applySettings(d, in.Mode, in.domainSettingsIn); err != nil {
			return nil, domainSavedOut{}, err
		}
		changes := audit.Domain(&old, d)
		if len(changes) == 0 {
			return nil, domainSavedOut{}, userErrf("nothing to change: the domain already has these settings")
		}
		if err := s.domains.Update(d.ID, d); err != nil {
			return nil, domainSavedOut{}, s.internal("update domain", err)
		}
		s.auditEntity(ctx, auth, "domain", "update", d.ID, map[string]any{"name": d.Domain, "changes": changes})
		out := domainSavedOut{Domain: d.Domain, Changed: changedFields(changes), Outdated: []string{}, Next: domainNext}
		for _, dep := range d.Deployments {
			out.Outdated = append(out.Outdated, dep.ServerName)
		}
		return nil, out, nil
	})
}

// ---- deploy_domain

type deployDomainIn struct {
	Domain      string   `json:"domain" jsonschema:"a domain from list_domains"`
	Servers     []string `json:"servers" jsonschema:"names of the MTA servers to deploy to"`
	ConfirmCode string   `json:"confirm_code,omitempty" jsonschema:"the code of the WARNING the person agreed to"`
}

type deployResultOut struct {
	Server   string `json:"server"`
	Deployed bool   `json:"deployed"`
	Error    string `json:"error,omitempty"`
}

type deployDomainOut struct {
	Domain  string            `json:"domain"`
	Servers []deployResultOut `json:"servers"`
}

// deployServers checks the names given to deploy_domain.
func (s *Server) deployServers(in []string) ([]string, error) {
	known := s.mtaNames()
	if len(known) == 0 {
		return nil, userErrf("no MTA servers are configured")
	}
	var out []string
	for _, n := range in {
		n = strings.TrimSpace(n)
		if !slices.Contains(known, n) {
			shown, _ := capText(n, 60)
			return nil, userErrf("server %q not found; the servers are: %s", shown, strings.Join(known, ", "))
		}
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, userErrf("name the servers to deploy to; the servers are: %s", strings.Join(known, ", "))
	}
	slices.Sort(out)
	return out, nil
}

// deployEffect says what a deployment changes on a server that answered.
func deployEffect(d *models.Domain, onServer *sendry.Domain) string {
	if onServer == nil {
		return "does not have the domain, it will be added"
	}
	fields := drift.Diff(d, func() *models.DKIMKey { return d.DKIMKey }, onServer)
	if len(fields) == 0 {
		return "already has these settings, they are sent again"
	}
	for i, f := range fields {
		switch {
		case f == "mode":
			fields[i] = fmt.Sprintf("mode (%s -> %s)", cleanText(drift.ModeOrDefault(onServer.Mode), 20), drift.ModeOrDefault(d.Mode))
		case f == "dkim" && !d.DKIMEnabled:
			fields[i] = "dkim (the server STOPS signing the mail)"
		case f == "dkim":
			fields[i] = fmt.Sprintf("dkim (signs with selector %s)", d.DKIMKey.Selector)
		}
	}
	return "will change: " + strings.Join(fields, ", ")
}

// deployRisks are the consequences the person must know before agreeing. The
// redirect and copy addresses are shown in full whatever the rights: they are
// settings, and nobody can agree to "a copy of all mail goes to @gmail.com".
func (s *Server) deployRisks(ctx context.Context, d *models.Domain) []string {
	var out []string
	switch drift.ModeOrDefault(d.Mode) {
	case "production":
		out = append(out, "Mode production: mail from the domain goes to real recipients.")
	case "sandbox":
		out = append(out, "Mode sandbox: mail from the domain is captured and NOT delivered to anybody.")
	case "redirect":
		out = append(out, "Mode redirect: ALL mail from the domain goes to "+cleanText(strings.Join(d.RedirectTo, ", "), 4000)+" instead of its recipients.")
	case "bcc":
		out = append(out, "Mode bcc: a copy of ALL mail from the domain goes to "+cleanText(strings.Join(d.BCCTo, ", "), 4000)+".")
	}
	if !d.DKIMEnabled {
		return append(out, "DKIM is off: the mail is not signed.")
	}
	name := d.DKIMKey.Selector + "._domainkey." + d.DKIMKey.Domain
	ctx, cancel := context.WithTimeout(ctx, dnsTimeout)
	defer cancel()
	records, err := s.lookupTXT(ctx, name)
	var dnsErr *net.DNSError
	want := dnssync.DKIMPublicKey(d.DKIMKey.DNSRecord)
	switch {
	case err != nil && !(errors.As(err, &dnsErr) && dnsErr.IsNotFound):
		out = append(out, "The DKIM record "+name+" could not be checked in DNS now; if it is not published, receivers will reject the signature.")
	case len(records) == 0:
		out = append(out, "The DKIM record "+name+" is NOT PUBLISHED in DNS: the mail will be signed with a key nobody can check, which spoils delivery. Publish it first.")
	case len(records) > 1 || dnssync.DKIMPublicKey(records[0]) != want:
		out = append(out, "The DKIM record "+name+" in DNS is NOT the panel's key (or there are several records): receivers will reject the signature. Fix the record first.")
	}
	return out
}

func (s *Server) addDeployDomain(srv *sdk.Server, auth *models.MCPAuth) {
	sdk.AddTool(srv, &sdk.Tool{
		Name: "deploy_domain",
		Description: "Send the panel's settings of a domain, with its DKIM key, to the named MTA servers. THIS CHANGES HOW LIVE SERVERS SEND MAIL: it replaces all settings of the domain there. " +
			"The first call changes nothing and answers with a WARNING of what will change on each server and a confirm_code: show the warning to the person as it is, and repeat the call with the code only after their explicit yes in this conversation. " +
			"All the servers must answer; leave out one that is offline.",
		Annotations: &sdk.ToolAnnotations{Title: "Deploy domain", DestructiveHint: ptr(true), IdempotentHint: true, OpenWorldHint: ptr(true)},
	}, func(ctx context.Context, _ *sdk.CallToolRequest, in deployDomainIn) (*sdk.CallToolResult, deployDomainOut, error) {
		d, err := s.panelDomain(in.Domain)
		if err != nil {
			return nil, deployDomainOut{}, err
		}
		servers, err := s.deployServers(in.Servers)
		if err != nil {
			return nil, deployDomainOut{}, err
		}
		if d.DKIMEnabled && d.DKIMKey == nil {
			return nil, deployDomainOut{}, userErrf("DKIM is on but no key is linked to the domain; link one with update_domain (dkim_selector)")
		}

		answers := perServer(servers, func(name string) drift.Answer { return s.askDomain(ctx, name, d.Domain) })
		var effects []string
		state := make([]*sendry.Domain, len(servers))
		for i, a := range answers {
			if a.Err != nil {
				return nil, deployDomainOut{}, userErrf("server %s: %s; nothing was deployed, leave it out or try later", servers[i], mtaError(a.Err))
			}
			state[i] = a.Domain
			effects = append(effects, servers[i]+" "+deployEffect(d, a.Domain))
		}
		risks := s.deployRisks(ctx, d)
		if ok, code := s.confirm(auth, in.ConfirmCode, "deploy_domain", d.ID, d.ConfigHash(), servers, state, risks); !ok {
			return nil, deployDomainOut{}, s.refused(auth, "deploy_domain", "needs confirmation", userErrf(
				"WARNING: this changes how live mail servers handle domain %s. %s. %s Nothing was deployed. "+
					"Show this warning to the person, and only after their explicit yes repeat the call with confirm_code %q",
				d.Domain, strings.Join(effects, "; "), strings.Join(risks, " "), code))
		}

		deployer := domainops.Deployer{Sendry: s.sendry, Domains: s.domains, DKIM: s.dkim, Logger: s.logger}
		out := deployDomainOut{Domain: d.Domain}
		for _, name := range servers {
			err := s.deployTo(ctx, deployer, d, name)
			details := map[string]any{"name": d.Domain, "server": name, "outcome": "ok"}
			res := deployResultOut{Server: name, Deployed: err == nil}
			if err != nil {
				s.logger.Error("MCP: domain deployment failed", "domain", d.Domain, "server", name, "error", err)
				res.Error = storedMTAError(err.Error())
				details["outcome"], details["error"] = "error", err.Error()
			}
			s.auditEntity(ctx, auth, "domain", "deploy", d.ID, details)
			out.Servers = append(out.Servers, res)
		}
		return nil, out, nil
	})
}

func (s *Server) deployTo(ctx context.Context, deployer domainops.Deployer, d *models.Domain, server string) error {
	ctx, cancel := context.WithTimeout(ctx, mtaTimeout)
	defer cancel()
	defer s.onDeploy(server)
	return deployer.Deploy(ctx, d, server)
}

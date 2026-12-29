package handlers

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/stats"
)

// mailProvider is a ready set of recipient domains for the rule form.
type mailProvider struct {
	Name    string
	Domains []string
}

var mailProviders = []mailProvider{
	{"Apple", []string{"icloud.com", "me.com", "mac.com"}},
	{"Mail.ru", []string{"mail.ru", "bk.ru", "inbox.ru", "list.ru", "internet.ru", "vk.com"}},
	{"Yandex", []string{"yandex.ru", "ya.ru", "yandex.com", "yandex.by", "yandex.kz"}},
	{"Gmail", []string{"gmail.com", "googlemail.com"}},
}

// retryErrors are the errors another server can help with. A wrong address or
// a full mailbox is the same for every server.
var retryErrors = []stats.ErrorType{
	stats.ErrorSpam, stats.ErrorRejected, stats.ErrorBlocked,
	stats.ErrorTempUnavailable, stats.ErrorDomainUnreachable, stats.ErrorTechnical,
}

var recipientDomainPattern = regexp.MustCompile(`^[\p{L}\p{N}-]+(\.[\p{L}\p{N}-]+)+$`)

// deliveryRoute is a rule as the pages show it: To names a whole provider
// instead of listing its domains, Back is the domain whose page it is on.
type deliveryRoute struct {
	models.DeliveryRule
	To    []string
	Retry []stats.ErrorType
	Back  string
}

func newDeliveryRoute(rule models.DeliveryRule) deliveryRoute {
	route := deliveryRoute{DeliveryRule: rule}
	named := map[string]bool{}
	for _, p := range mailProviders {
		if !slices.ContainsFunc(p.Domains, func(d string) bool { return !slices.Contains(rule.Domains, d) }) {
			route.To = append(route.To, p.Name)
			for _, d := range p.Domains {
				named[d] = true
			}
		}
	}
	for _, d := range rule.Domains {
		if !named[d] {
			route.To = append(route.To, d)
		}
	}
	for _, t := range rule.RetryOn {
		route.Retry = append(route.Retry, stats.ErrorType(t))
	}
	return route
}

// deliveryRoutes returns the routes of all rules, or for the page of a domain
// those that apply to its mail.
func deliveryRoutes(rules models.DeliveryRules, domain string) []deliveryRoute {
	var routes []deliveryRoute
	for _, rule := range rules {
		if domain == "" || rule.FromDomain == "" || rule.FromDomain == domain {
			route := newDeliveryRoute(rule)
			route.Back = domain
			routes = append(routes, route)
		}
	}
	return routes
}

// ruleFormError is a mistake in the rule form: Key is its translation, with
// Domain filled in, Text the English fallback.
type ruleFormError struct{ Key, Text, Domain string }

// DeliveryRules lists the rules.
func (h *Handlers) DeliveryRules(w http.ResponseWriter, r *http.Request) {
	rules, ok := h.loadDeliveryRules(w, r)
	if !ok {
		return
	}
	h.render(w, r, "delivery_rules", map[string]any{
		"Title":  "Delivery rules",
		"Active": "delivery_rules",
		"User":   h.getUserFromContext(r),
		"Routes": deliveryRoutes(rules, ""),
	})
}

// DeliveryRuleNew shows the form of a new rule; ?domain= is its sender domain
// when the form is opened from the page of the domain.
func (h *Handlers) DeliveryRuleNew(w http.ResponseWriter, r *http.Request) {
	domain := r.URL.Query().Get("domain")
	h.deliveryRuleForm(w, r, http.StatusOK, models.DeliveryRule{FromDomain: domain}, domain, nil)
}

// DeliveryRuleEdit shows the form of a rule; ?back= is the domain whose page
// the form is opened from.
func (h *Handlers) DeliveryRuleEdit(w http.ResponseWriter, r *http.Request) {
	rules, ok := h.loadDeliveryRules(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	i := slices.IndexFunc(rules, func(rule models.DeliveryRule) bool { return rule.ID == id })
	if i < 0 {
		h.error(w, r, http.StatusNotFound, "Rule not found")
		return
	}
	h.deliveryRuleForm(w, r, http.StatusOK, rules[i], r.URL.Query().Get("back"), nil)
}

func (h *Handlers) loadDeliveryRules(w http.ResponseWriter, r *http.Request) (models.DeliveryRules, bool) {
	rules, err := h.deliveryRules.List()
	if err != nil {
		h.logger.Error("failed to load delivery rules", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load delivery rules")
		return nil, false
	}
	return rules, true
}

// senderDomain is a panel domain in the rule form with the servers it is on.
type senderDomain struct {
	Name    string
	Servers []string
}

func (h *Handlers) deliveryRuleForm(w http.ResponseWriter, r *http.Request, status int, rule models.DeliveryRule, back string, formErr *ruleFormError) {
	list, err := h.domains.List(models.DomainFilter{})
	if err != nil {
		h.logger.Error("failed to load domains", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load domains")
		return
	}
	var domains []senderDomain
	known := rule.FromDomain == ""
	for _, d := range list {
		deployments, err := h.domains.GetDeployments(d.ID)
		if err != nil {
			h.logger.Error("failed to load deployments", "domain", d.Domain, "error", err)
			h.error(w, r, http.StatusInternalServerError, "Failed to load domains")
			return
		}
		sender := senderDomain{Name: d.Domain}
		for _, dep := range deployments {
			if dep.Status == "deployed" || dep.Status == "outdated" { // outdated: there, with older settings
				sender.Servers = append(sender.Servers, dep.ServerName)
			}
		}
		domains = append(domains, sender)
		known = known || d.Domain == rule.FromDomain
	}
	if !known { // the domain was deleted, its rule was not
		domains = append(domains, senderDomain{Name: rule.FromDomain})
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	h.render(w, r, "delivery_rule_edit", map[string]any{
		"Title":       "Delivery rule",
		"Active":      "delivery_rules",
		"User":        h.getUserFromContext(r),
		"Rule":        rule,
		"IsRetry":     rule.IsRetry() || r.FormValue("kind") == "retry",
		"Route":       newDeliveryRoute(rule),
		"Back":        h.deliveryRulesURL(back),
		"BackDomain":  back,
		"Error":       formErr,
		"Domains":     domains,
		"Servers":     h.sendry.GetServers(),
		"Providers":   mailProviders,
		"RetryErrors": retryErrors,
	})
}

// deliveryRulesURL is the page to return to from the form: that of the domain
// it was opened from, or the list of the rules.
func (h *Handlers) deliveryRulesURL(domain string) string {
	if domain != "" {
		if d, err := h.domains.GetByDomain(domain); err == nil && d != nil {
			return "/domains/" + d.ID + "#delivery-rules"
		}
	}
	return "/delivery-rules"
}

// parseDeliveryRule reads the rule form. The rule is returned with a mistake
// too, to show the form again as it was filled in.
func (h *Handlers) parseDeliveryRule(r *http.Request) (models.DeliveryRule, *ruleFormError) {
	rule := models.DeliveryRule{ID: r.PathValue("id"), FromDomain: strings.ToLower(strings.TrimSpace(r.FormValue("from_domain")))}
	badDomain := ""
	for _, d := range strings.FieldsFunc(strings.ToLower(r.FormValue("domains")), func(c rune) bool {
		return strings.ContainsRune(", ;\r\n\t", c)
	}) {
		d = strings.TrimPrefix(d, "@")
		if !recipientDomainPattern.MatchString(d) && badDomain == "" {
			badDomain = d
		}
		if !slices.Contains(rule.Domains, d) {
			rule.Domains = append(rule.Domains, d)
		}
	}
	retry := r.FormValue("kind") == "retry"
	for _, t := range retryErrors {
		if retry && slices.Contains(r.Form["retry_on"], string(t)) {
			rule.RetryOn = append(rule.RetryOn, string(t))
		}
	}
	for _, s := range h.sendry.GetServers() {
		if slices.Contains(r.Form["servers"], s.Name) {
			rule.Servers = append(rule.Servers, s.Name)
		}
	}
	switch {
	case badDomain != "":
		return rule, &ruleFormError{"infra.dr_err_domain", "Invalid recipient domain: " + badDomain, badDomain}
	case retry && len(rule.RetryOn) == 0:
		return rule, &ruleFormError{Key: "infra.dr_err_errors", Text: "Choose the errors to send again after"}
	case !retry && rule.FromDomain == "" && len(rule.Domains) == 0:
		return rule, &ruleFormError{Key: "infra.dr_err_all", Text: "Choose a sender domain or recipient domains: otherwise all mail would go through these servers"}
	case !retry && len(rule.Servers) == 0:
		return rule, &ruleFormError{Key: "infra.dr_err_servers", Text: "Choose the servers to send through"}
	}
	return rule, nil
}

// DeliveryRuleSave creates a rule, or changes the one given in the path.
func (h *Handlers) DeliveryRuleSave(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}
	back := r.FormValue("back")
	rule, formErr := h.parseDeliveryRule(r)
	if formErr == nil && rule.FromDomain != "" {
		domain, err := h.domains.GetByDomain(rule.FromDomain)
		if err != nil {
			h.logger.Error("failed to load the sender domain", "error", err)
			h.error(w, r, http.StatusInternalServerError, "Failed to load domains")
			return
		}
		if domain == nil {
			formErr = &ruleFormError{"infra.dr_err_sender", "The panel has no sender domain " + rule.FromDomain, rule.FromDomain}
		}
	}
	if formErr != nil {
		h.deliveryRuleForm(w, r, http.StatusBadRequest, rule, back, formErr)
		return
	}

	action := "create"
	if rule.ID != "" {
		action = "update"
	}
	var taken *repository.RuleTakenError
	switch err := h.deliveryRules.Save(&rule); {
	case errors.As(err, &taken):
		formErr := &ruleFormError{"infra.dr_err_taken", taken.Error(), taken.Domain}
		if taken.Domain == "" {
			formErr.Key = "infra.dr_err_taken_all"
		}
		h.deliveryRuleForm(w, r, http.StatusConflict, rule, back, formErr)
		return
	case errors.Is(err, sql.ErrNoRows):
		h.error(w, r, http.StatusNotFound, "Rule not found")
		return
	case err != nil:
		h.logger.Error("failed to save delivery rule", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to save the rule")
		return
	}
	h.auditDeliveryRule(r, action, rule)
	http.Redirect(w, r, h.deliveryRulesURL(back), http.StatusSeeOther)
}

// DeliveryRuleDelete removes a rule.
func (h *Handlers) DeliveryRuleDelete(w http.ResponseWriter, r *http.Request) {
	rules, ok := h.loadDeliveryRules(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	for _, rule := range rules {
		if rule.ID != id {
			continue
		}
		if err := h.deliveryRules.Delete(id); err != nil {
			h.logger.Error("failed to delete delivery rule", "error", err)
			h.error(w, r, http.StatusInternalServerError, "Failed to delete the rule")
			return
		}
		h.auditDeliveryRule(r, "delete", rule)
	}
	http.Redirect(w, r, "/delivery-rules", http.StatusSeeOther)
}

func (h *Handlers) auditDeliveryRule(r *http.Request, action string, rule models.DeliveryRule) {
	name := strings.Join(rule.Domains, ", ")
	if rule.FromDomain != "" {
		name = strings.TrimSuffix(rule.FromDomain+": "+name, ": ")
	}
	h.settings.LogAction(r, middleware.GetUserID(r), middleware.GetUserEmail(r), action, "delivery_rule", rule.ID,
		auditJSON(map[string]any{"name": name, "servers": rule.Servers, "retry_on": rule.RetryOn}))
}

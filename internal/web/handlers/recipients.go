package handlers

import (
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/foxzi/sendry/internal/web/audit"
	"github.com/foxzi/sendry/internal/web/middleware"
	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
)

// The audience search also looks for addresses in all lists: from this many
// characters, at most this many rows.
const (
	addressSearchMin   = 3
	addressSearchLimit = 50
)

func (h *Handlers) RecipientListList(w http.ResponseWriter, r *http.Request) {
	search := r.URL.Query().Get("search")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit := 20
	offset := (page - 1) * limit

	filter := models.RecipientListFilter{
		Search: search,
		Limit:  limit,
		Offset: offset,
	}

	lists, total, err := h.recipients.ListLists(filter)
	if err != nil {
		h.logger.Error("failed to list recipient lists", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load recipient lists")
		return
	}

	h.fillListUsage(lists)
	totalPages := (total + limit - 1) / limit

	// The same query also finds addresses in all lists, on the first page only
	var addresses []models.RecipientMembership
	addressesMore := false
	if q := strings.TrimSpace(search); page == 1 && utf8.RuneCountInString(q) >= addressSearchMin {
		addresses, err = h.recipients.FindByEmail(q, addressSearchLimit+1)
		if err != nil {
			h.logger.Error("failed to search addresses", "error", err)
		}
		if len(addresses) > addressSearchLimit {
			addresses, addressesMore = addresses[:addressSearchLimit], true
		}
	}

	data := map[string]any{
		"Title":          "Audience",
		"Active":         "recipients",
		"User":           h.getUserFromContext(r),
		"Lists":          lists,
		"Total":          total,
		"Page":           page,
		"TotalPages":     totalPages,
		"Search":         search,
		"Addresses":      addresses,
		"AddressesMore":  addressesMore,
		"AddressesLimit": addressSearchLimit,
	}

	h.render(w, r, "recipients", data)
}

// fillListUsage sets UsedBy on the lists, so the delete button can explain
// up front why a list cannot be deleted instead of failing after a confirm.
func (h *Handlers) fillListUsage(lists []models.RecipientList) {
	ids := make([]string, len(lists))
	for i := range lists {
		ids[i] = lists[i].ID
	}
	used, err := h.recipients.CampaignsUsingLists(ids)
	if err != nil {
		// the delete itself is still refused by the database
		h.logger.Error("failed to load campaigns using lists", "error", err)
		return
	}
	for i := range lists {
		lists[i].UsedBy = used[lists[i].ID]
	}
}

func (h *Handlers) RecipientListNew(w http.ResponseWriter, r *http.Request) {
	data := map[string]any{
		"Title":  "New recipient list",
		"Active": "recipients",
		"User":   h.getUserFromContext(r),
	}

	h.render(w, r, "recipient_list_new", data)
}

func (h *Handlers) RecipientListCreate(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	list := &models.RecipientList{
		Name:        r.FormValue("name"),
		Description: r.FormValue("description"),
		SourceType:  "manual",
	}

	if list.Name == "" {
		h.error(w, r, http.StatusBadRequest, "Name is required")
		return
	}

	if err := h.recipients.CreateList(list); err != nil {
		h.logger.Error("failed to create recipient list", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to create recipient list")
		return
	}

	h.logAudit(r, "create", "recipient_list", list.ID, map[string]any{"name": list.Name})

	http.Redirect(w, r, "/recipients/"+list.ID, http.StatusSeeOther)
}

func (h *Handlers) RecipientListView(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	list, err := h.recipients.GetListByID(id)
	if err != nil {
		h.logger.Error("failed to get recipient list", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load recipient list")
		return
	}
	if list == nil {
		h.error(w, r, http.StatusNotFound, "Recipient list not found")
		return
	}

	// Get recipients with pagination
	search := r.URL.Query().Get("search")
	status := r.URL.Query().Get("status")
	tag := r.URL.Query().Get("tag")
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	limit := 50
	offset := (page - 1) * limit

	filter := models.RecipientFilter{
		ListID: id,
		Search: search,
		Status: status,
		Tag:    tag,
		Limit:  limit,
		Offset: offset,
	}

	recipients, total, err := h.recipients.ListRecipients(filter)
	if err != nil {
		h.logger.Error("failed to list recipients", "error", err)
	}

	tags, _ := h.recipients.GetTags(id)
	one := []models.RecipientList{*list}
	h.fillListUsage(one)
	list.UsedBy = one[0].UsedBy

	totalPages := (total + limit - 1) / limit

	// The state comes from the list loaded above (an unreadable list is an
	// error page, not a page without the banner), and the form carries the MCP
	// mark of that very load: the review is refused if MCP changes the list
	// before the button is pressed.
	data := map[string]any{
		"NeedsReview": repository.NeedsReviewOf(list),
		"ReviewToken": repository.ReviewToken(list),
		"ReviewStale": r.URL.Query().Get("review") == "stale",
		"Title":       list.Name,
		"Active":      "recipients",
		"User":        h.getUserFromContext(r),
		"List":        list,
		"Recipients":  recipients,
		"Total":       total,
		"Page":        page,
		"TotalPages":  totalPages,
		"Search":      search,
		"Status":      status,
		"Tag":         tag,
		"Tags":        tags,
	}

	h.render(w, r, "recipient_list_view", data)
}

// RecipientListReview records that a person checked the recipients of a list
// that was changed through MCP; MCP pilots to the list are allowed again until
// the next MCP change. There is deliberately no MCP tool for it.
func (h *Handlers) RecipientListReview(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	email := middleware.GetUserEmail(r)

	switch err := h.recipients.MarkReviewed(id, email, r.FormValue("token")); {
	case errors.Is(err, repository.ErrListNotFound):
		h.error(w, r, http.StatusNotFound, "Recipient list not found")
		return
	case errors.Is(err, repository.ErrListChangedSinceOpened):
		// the person has not seen what MCP added: show the list again
		http.Redirect(w, r, "/recipients/"+id+"?review=stale", http.StatusSeeOther)
		return
	case err != nil:
		h.logger.Error("failed to mark recipient list reviewed", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to mark the list as reviewed")
		return
	}
	h.settings.LogAction(r, middleware.GetUserID(r), email, "review", "recipient_list", id, `{"source":"panel"}`)

	http.Redirect(w, r, "/recipients/"+id, http.StatusSeeOther)
}

func (h *Handlers) RecipientListEdit(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	list, err := h.recipients.GetListByID(id)
	if err != nil {
		h.logger.Error("failed to get recipient list", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load recipient list")
		return
	}
	if list == nil {
		h.error(w, r, http.StatusNotFound, "Recipient list not found")
		return
	}

	data := map[string]any{
		"Title":  "Edit " + list.Name,
		"Active": "recipients",
		"User":   h.getUserFromContext(r),
		"List":   list,
	}

	h.render(w, r, "recipient_list_edit", data)
}

func (h *Handlers) RecipientListUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	list, err := h.recipients.GetListByID(id)
	if err != nil || list == nil {
		h.error(w, r, http.StatusNotFound, "Recipient list not found")
		return
	}

	old := *list
	list.Name = r.FormValue("name")
	list.Description = r.FormValue("description")

	if err := h.recipients.UpdateList(list); err != nil {
		h.logger.Error("failed to update recipient list", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to update recipient list")
		return
	}

	h.logAudit(r, "update", "recipient_list", id, map[string]any{"name": list.Name, "changes": audit.RecipientList(&old, list)})

	http.Redirect(w, r, "/recipients/"+id, http.StatusSeeOther)
}

func (h *Handlers) RecipientListDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	details := map[string]any{}
	list, err := h.recipients.GetListByID(id)
	if err != nil {
		h.logger.Error("failed to get recipient list", "error", err)
	} else if list != nil {
		details["name"], details["total"] = list.Name, list.TotalCount
	}

	if err := h.recipients.DeleteList(id); errors.Is(err, repository.ErrInUse) {
		h.errorKey(w, r, http.StatusConflict, "err.list_in_use", "Cannot delete the list: campaigns were sent to it. "+
			"Delete those campaigns first (their statistics are deleted too).")
		return
	} else if err != nil {
		h.logger.Error("failed to delete recipient list", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to delete recipient list")
		return
	}

	if list != nil {
		h.logAudit(r, "delete", "recipient_list", id, details)
	}

	http.Redirect(w, r, "/recipients", http.StatusSeeOther)
}

func (h *Handlers) RecipientImportPage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	list, err := h.recipients.GetListByID(id)
	if err != nil || list == nil {
		h.error(w, r, http.StatusNotFound, "Recipient list not found")
		return
	}

	data := map[string]any{
		"Title":  "Import to " + list.Name,
		"Active": "recipients",
		"User":   h.getUserFromContext(r),
		"List":   list,
	}

	h.render(w, r, "recipient_import", data)
}

// importErrorsShown is how many error lines the import result page lists.
const importErrorsShown = 100

func (h *Handlers) RecipientImport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	list, err := h.recipients.GetListByID(id)
	if err != nil || list == nil {
		h.error(w, r, http.StatusNotFound, "Recipient list not found")
		return
	}

	// Parse multipart form (max 10MB)
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		h.error(w, r, http.StatusBadRequest, "Failed to parse form")
		return
	}

	file, _, err := r.FormFile("file")
	if err != nil {
		h.error(w, r, http.StatusBadRequest, "No file uploaded")
		return
	}
	defer file.Close()

	// Update source type to CSV
	list.SourceType = "csv"
	h.recipients.UpdateList(list)

	result, err := h.recipients.ImportCSV(id, file)
	if err != nil {
		h.logger.Error("failed to import CSV", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to import: "+err.Error())
		return
	}

	h.logAudit(r, "recipients_import", "recipient_list", id, map[string]any{
		"name": list.Name, "total": result.Total, "imported": result.Imported, "skipped": result.Skipped, "errors": len(result.Errors),
	})

	// the page lists the first rows only; the counters above hold the totals
	errorsMore := 0
	if len(result.Errors) > importErrorsShown {
		errorsMore = len(result.Errors) - importErrorsShown
		result.Errors = result.Errors[:importErrorsShown]
	}

	data := map[string]any{
		"Title":      "Import results",
		"Active":     "recipients",
		"User":       h.getUserFromContext(r),
		"List":       list,
		"Result":     result,
		"ErrorsMore": errorsMore,
	}

	h.render(w, r, "recipient_import_result", data)
}

// RecipientAdd handles adding a single recipient
func (h *Handlers) RecipientAdd(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	if err := r.ParseForm(); err != nil {
		h.error(w, r, http.StatusBadRequest, "Invalid form data")
		return
	}

	recipient := &models.Recipient{
		ListID:    id,
		Email:     repository.NormalizeEmail(r.FormValue("email")),
		Name:      strings.TrimSpace(plainText(r.FormValue("name"))),
		Variables: strings.TrimSpace(r.FormValue("variables")),
		Tags:      strings.TrimSpace(r.FormValue("tags")),
		Status:    "active",
	}

	if recipient.Email == "" {
		h.error(w, r, http.StatusBadRequest, "Email is required")
		return
	}
	if msg := repository.ValidateEmail(recipient.Email); msg != "" {
		shown := []rune(recipient.Email)
		if len(shown) > 100 {
			shown = append(shown[:100], '…')
		}
		h.error(w, r, http.StatusBadRequest, fmt.Sprintf("Cannot add %q: %s", string(shown), msg))
		return
	}
	if utf8.RuneCountInString(recipient.Name) > recipientNameMax {
		h.error(w, r, http.StatusBadRequest, fmt.Sprintf("Name is too long (max %d characters)", recipientNameMax))
		return
	}
	// broken JSON here would break the tag filter and the segment hints of the whole list
	if recipient.Variables != "" && storedVariables(recipient.Variables) == nil {
		h.error(w, r, http.StatusBadRequest, "Variables must be a JSON object")
		return
	}
	if recipient.Tags != "" && recipientTags(recipient.Tags) == nil {
		h.error(w, r, http.StatusBadRequest, "Tags must be a JSON array of strings")
		return
	}

	if err := h.recipients.AddRecipient(recipient); err != nil {
		h.logger.Error("failed to add recipient", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to add recipient")
		return
	}

	h.logAudit(r, "recipients_add", "recipient_list", id, map[string]any{"email": recipient.Email})

	http.Redirect(w, r, "/recipients/"+id, http.StatusSeeOther)
}

// RecipientDelete handles deleting a single recipient
func (h *Handlers) RecipientDelete(w http.ResponseWriter, r *http.Request) {
	listID := r.PathValue("id")
	recipientID := r.PathValue("recipientId")

	rec, err := h.recipients.GetRecipient(listID, recipientID)
	if err != nil {
		h.logger.Error("failed to get recipient", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to load recipient")
		return
	}
	if rec == nil {
		h.error(w, r, http.StatusNotFound, "Recipient not found")
		return
	}

	err = h.recipients.DeleteRecipient(recipientID, listID)
	switch {
	case errors.Is(err, repository.ErrRecipientUnsubscribed):
		h.errorKey(w, r, http.StatusConflict, "err.recipient_unsubscribed", "Cannot delete an unsubscribed recipient: "+
			"the address would be added back as active by the next import.")
		return
	case errors.Is(err, repository.ErrInUse):
		h.errorKey(w, r, http.StatusConflict, "err.recipient_in_use", "Cannot delete the recipient: campaigns were sent to this address. "+
			"Set the status to unsubscribed to stop sending to it.")
		return
	case err != nil:
		h.logger.Error("failed to delete recipient", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to delete recipient")
		return
	}
	h.auditRecipient(r, "recipient_delete", listID, "email="+repository.NormalizeEmail(rec.Email))

	http.Redirect(w, r, "/recipients/"+listID, http.StatusSeeOther)
}

// RecipientListExport exports recipients to CSV using streaming to avoid memory issues
func (h *Handlers) RecipientListExport(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")

	list, err := h.recipients.GetListByID(id)
	if err != nil || list == nil {
		h.error(w, r, http.StatusNotFound, "Recipient list not found")
		return
	}

	// Stream recipients directly from database to avoid loading all into memory
	rows, err := h.recipients.StreamRecipients(id)
	if err != nil {
		h.logger.Error("failed to stream recipients for export", "error", err)
		h.error(w, r, http.StatusInternalServerError, "Failed to export recipients")
		return
	}
	defer rows.Close()

	// Set headers for CSV download
	filename := fmt.Sprintf("%s-recipients.csv", sanitizeFilename(list.Name))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))

	writer := csv.NewWriter(w)
	defer writer.Flush()

	// Write header
	header := []string{"email", "name", "status", "variables", "tags"}
	if err := writer.Write(header); err != nil {
		h.logger.Error("failed to write CSV header", "error", err)
		return
	}

	// Stream and write recipients one by one
	count := 0
	for rows.Next() {
		rec, err := h.recipients.ScanRecipient(rows)
		if err != nil {
			h.logger.Error("failed to scan recipient", "error", err)
			continue
		}

		row := []string{
			rec.Email,
			rec.Name,
			rec.Status,
			rec.Variables,
			rec.Tags,
		}
		if err := writer.Write(row); err != nil {
			h.logger.Error("failed to write CSV row", "error", err)
			return
		}
		count++
	}

	if err := rows.Err(); err != nil {
		h.logger.Error("error iterating recipients", "error", err)
	}

	h.logger.Info("recipients exported", "list_id", id, "count", count)
}

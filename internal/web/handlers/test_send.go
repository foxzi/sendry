package handlers

import (
	"net/http"
	"net/mail"
	"strings"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// sendTest sends a test email through a Sendry MTA and records it in the send
// history as a test: it counts in the statistics like any other email from the
// server, and the worker follows its delivery status on the MTA.
func (h *Handlers) sendTest(r *http.Request, client *sendry.Client, serverName, templateID string, req *sendry.SendRequest) (*sendry.SendResponse, error) {
	send := h.recordTestSend(r, req.From, req.To, req.Subject, templateID, serverName)

	resp, err := client.Send(r.Context(), req)
	if send != nil {
		if err != nil {
			h.updateSendStatus(send.ID, models.SendStatusFailed, err.Error(), "", nil)
		} else {
			h.updateSendStatus(send.ID, models.SendStatusQueued, "", resp.ID, nil)
		}
	}
	return resp, err
}

// recordTestSend creates a pending test send record. A failure to record does
// not stop the email: it is logged and nil is returned.
func (h *Handlers) recordTestSend(r *http.Request, from string, to []string, subject, templateID, serverName string) *models.Send {
	send := &models.Send{
		Kind:         models.SendKindTest,
		FromAddress:  from,
		ToAddresses:  repository.ToJSON(to),
		Subject:      subject,
		TemplateID:   templateID,
		SenderDomain: senderDomain(from),
		ServerName:   serverName,
		Status:       models.SendStatusPending,
		ClientIP:     h.proxies.ClientIP(r),
	}
	if err := h.sends.Create(send); err != nil {
		h.logger.Error("failed to record test send", "error", err)
		return nil
	}
	return send
}

func (h *Handlers) updateSendStatus(id, status, errorMsg, serverMsgID string, sentAt *time.Time) {
	if err := h.sends.UpdateStatus(id, status, errorMsg, serverMsgID, sentAt); err != nil {
		h.logger.Error("failed to update test send status", "send_id", id, "error", err)
	}
}

// senderDomain returns the domain of a From address, with or without a display name
func senderDomain(from string) string {
	if a, err := mail.ParseAddress(from); err == nil {
		from = a.Address
	}
	return extractDomainFromEmail(strings.TrimSpace(from))
}

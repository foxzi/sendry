package handlers

import (
	"context"
	"net/http"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// sendTest sends a test email through a Sendry MTA and records it in the send
// history as a test: it counts in the statistics like any other email from the
// server, and the worker follows its delivery status on the MTA. It is audited too.
func (h *Handlers) sendTest(r *http.Request, client *sendry.Client, serverName, templateID string, req *sendry.SendRequest) (*sendry.SendResponse, error) {
	send := h.recordTestSend(r, req.From, req.To, req.Subject, templateID, serverName)

	// The email must go out even if the browser drops the connection (a double
	// click aborts the first POST): the one-time token is already used.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 35*time.Second)
	defer cancel()
	resp, err := client.Send(ctx, req)
	if send != nil {
		if err != nil {
			h.updateSendStatus(send.ID, models.SendStatusFailed, err.Error(), "", nil)
		} else {
			h.updateSendStatus(send.ID, models.SendStatusQueued, "", resp.ID, nil)
		}
	}
	details := map[string]any{"from": req.From, "to": req.To, "server": serverName}
	if err != nil {
		auditOutcome(details, err)
	}
	if templateID != "" {
		h.logAudit(r, "test_send", "template", templateID, details)
	} else {
		h.logAudit(r, "test_send", "server", serverName, details)
	}
	return resp, err
}

// recordTestSend creates a pending test send record. A failure to record does
// not stop the email: it is logged and nil is returned.
func (h *Handlers) recordTestSend(r *http.Request, from string, to []string, subject, templateID, serverName string) *models.Send {
	send, err := h.sends.RecordTest(from, to, subject, templateID, serverName, h.proxies.ClientIP(r))
	if err != nil {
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
	return repository.SenderDomain(from)
}

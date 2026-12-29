package worker

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
	"github.com/foxzi/sendry/internal/web/stats"
)

// keptMessageMaxAge is longer than an MTA keeps trying: a message kept longer
// belongs to a send whose server will never report the result.
const keptMessageMaxAge = 3 * 24 * time.Hour

// retryElsewhere sends an email that a server has finally failed to deliver
// through another server, if a delivery rule says so for this error. Each
// server gets one attempt. It returns false when the send stays failed; with
// an error nothing has been sent and the next poll can try again.
func (w *Worker) retryElsewhere(id, errorMsg string) (bool, error) {
	message, err := w.sends.Message(id)
	if err != nil || message == "" {
		return false, err
	}
	var req sendry.SendRequest
	if err := json.Unmarshal([]byte(message), &req); err != nil {
		w.logger.Error("failed to parse the kept message", "send_id", id, "error", err)
		return false, nil
	}
	send, err := w.sends.GetByID(id)
	if err != nil || send == nil || len(req.To) != 1 {
		return false, err
	}
	rules, err := w.rules.List()
	if err != nil {
		return false, err
	}
	rule := rules.Retry(send.FromAddress, req.To[0])
	if rule == nil || !slices.Contains(rule.RetryOn, string(stats.ClassifyError(errorMsg))) {
		return false, nil
	}
	domain, err := w.domains.GetByDomain(send.SenderDomain)
	if err != nil || domain == nil || !domain.DeliversOnlyToRecipients() {
		return false, err
	}
	attempts, err := w.sends.Attempts(id)
	if err != nil {
		return false, err
	}
	tried := []string{send.ServerName}
	for _, a := range attempts {
		tried = append(tried, a.ServerName)
	}

	failed := models.SendAttempt{ServerName: send.ServerName, ServerMsgID: send.ServerMsgID, ErrorMessage: errorMsg}
	handedOver := false
	for _, dep := range domain.Deployments {
		if dep.Status != "deployed" || slices.Contains(tried, dep.ServerName) ||
			(len(rule.Servers) > 0 && !slices.Contains(rule.Servers, dep.ServerName)) {
			continue
		}
		client, err := w.sendry.GetClient(dep.ServerName)
		if err != nil {
			continue
		}
		if !handedOver && w.ctx.Err() != nil {
			return false, w.ctx.Err() // stopping: leave it for the next start
		}
		moved, err := w.sends.HandOver(id, failed, dep.ServerName)
		if err != nil {
			if handedOver {
				break // the failure of the last server is recorded below
			}
			return false, err
		}
		if !moved {
			return true, nil // somebody else has changed the send
		}
		handedOver = true

		// Once handed over, the send is finished even if the worker is stopping
		resp, err := client.Send(context.WithoutCancel(w.ctx), &req)
		if err == nil {
			w.logger.Info("email sent again through another server", "send_id", id,
				"failed_server", failed.ServerName, "server", dep.ServerName, "error", failed.ErrorMessage)
			for range 3 { // without the message ID its result is never known
				if err = w.sends.UpdateStatus(id, models.SendStatusQueued, "", resp.ID, nil); err == nil {
					break
				}
			}
			return true, err
		}
		w.logger.Warn("another server did not take the email", "send_id", id, "server", dep.ServerName, "error", err)
		failed = models.SendAttempt{ServerName: dep.ServerName, ErrorMessage: err.Error()}
		if sendry.MayHaveAccepted(err) {
			break // a third server could deliver the email twice
		}
	}
	if !handedOver {
		return false, nil
	}
	// No other server has taken the email
	if err := w.sends.UpdateStatus(id, models.SendStatusFailed, failed.ErrorMessage, "", nil); err != nil {
		return true, err
	}
	return true, w.sends.DeleteMessage(id)
}

// cleanUpRetries closes, at the start and then once an hour, the sends whose
// hand-over was interrupted, and drops the messages nobody will need.
func (w *Worker) cleanUpRetries() {
	if time.Since(w.messagesPurgedAt) < time.Hour {
		return
	}
	w.messagesPurgedAt = time.Now()
	// No hand-over is under way here: the worker does them one by one, before this
	if n, err := w.sends.FailInterrupted("sending again was interrupted, the email may have been delivered"); err != nil {
		w.logger.Error("failed to close interrupted sends", "error", err)
	} else if n > 0 {
		w.logger.Warn("sending again was interrupted", "sends", n)
	}
	if err := w.sends.DeleteMessagesBefore(time.Now().Add(-keptMessageMaxAge)); err != nil {
		w.logger.Error("failed to delete old kept messages", "error", err)
	}
}

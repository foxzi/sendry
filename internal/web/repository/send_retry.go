package repository

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/foxzi/sendry/internal/web/models"
)

// SaveMessage keeps the ready message (JSON) of a send while a delivery rule
// may have to send it again. Messages can carry private links: drop them with
// DeleteMessage as soon as the delivery is over.
func (r *SendRepository) SaveMessage(sendID, message string) error {
	if _, err := r.db.Exec(`INSERT OR REPLACE INTO send_messages (send_id, message, created_at) VALUES (?, ?, ?)`,
		sendID, message, time.Now().UTC()); err != nil {
		return fmt.Errorf("save message: %w", err)
	}
	return nil
}

// Message returns the kept message of a send, "" when there is none.
func (r *SendRepository) Message(sendID string) (string, error) {
	var message string
	err := r.db.QueryRow(`SELECT message FROM send_messages WHERE send_id = ?`, sendID).Scan(&message)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("get message: %w", err)
	}
	return message, nil
}

// DeleteMessage drops the kept message of a send. Most sends have none: they
// cost a read, not a write.
func (r *SendRepository) DeleteMessage(sendID string) error {
	var kept bool
	if err := r.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM send_messages WHERE send_id = ?)`, sendID).Scan(&kept); err != nil || !kept {
		return err
	}
	_, err := r.db.Exec(`DELETE FROM send_messages WHERE send_id = ?`, sendID)
	return err
}

// DeleteMessagesBefore drops the messages kept since before cutoff: their
// servers never reported the end of the delivery.
func (r *SendRepository) DeleteMessagesBefore(cutoff time.Time) error {
	_, err := r.db.Exec(`DELETE FROM send_messages WHERE created_at < ?`, cutoff.UTC())
	return err
}

// FailInterrupted closes the sends handed over to a server and never marked as
// taken or refused by it: the panel stopped in between. They cannot be sent
// again, the server may have the email. It returns their number.
func (r *SendRepository) FailInterrupted(errorMsg string) (int64, error) {
	const interrupted = `status = 'pending' AND server_msg_id IS NULL AND id IN (SELECT send_id FROM send_attempts)`
	if _, err := r.db.Exec(`DELETE FROM send_messages WHERE send_id IN (SELECT id FROM sends WHERE ` + interrupted + `)`); err != nil {
		return 0, fmt.Errorf("fail interrupted sends: %w", err)
	}
	res, err := r.db.Exec(`UPDATE sends SET status = 'failed', error_message = ? WHERE `+interrupted, errorMsg)
	if err != nil {
		return 0, fmt.Errorf("fail interrupted sends: %w", err)
	}
	return res.RowsAffected()
}

// SetServer records the server that took the send.
func (r *SendRepository) SetServer(id, serverName string) error {
	_, err := r.db.Exec(`UPDATE sends SET server_name = ? WHERE id = ?`, serverName, id)
	return err
}

// HandOver records the failed attempt of the send and moves the send to the
// next server as pending. It is called before the message is sent there, so a
// crash in between cannot send the message twice. It returns false when the
// send is no longer at the server of the attempt.
func (r *SendRepository) HandOver(id string, failed models.SendAttempt, nextServer string) (bool, error) {
	tx, err := r.db.Begin()
	if err != nil {
		return false, fmt.Errorf("hand over send: %w", err)
	}
	defer tx.Rollback()

	res, err := tx.Exec(`
		UPDATE sends SET server_name = ?, server_msg_id = NULL, status = ?, error_message = NULL
		WHERE id = ? AND server_name = ? AND COALESCE(server_msg_id, '') = ? AND status IN (?, ?)`,
		nextServer, models.SendStatusPending,
		id, failed.ServerName, failed.ServerMsgID, models.SendStatusQueued, models.SendStatusPending)
	if err != nil {
		return false, fmt.Errorf("hand over send: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, nil
	}
	if _, err := tx.Exec(`INSERT INTO send_attempts (send_id, server_name, server_msg_id, error_message, created_at) VALUES (?, ?, ?, ?, ?)`,
		id, failed.ServerName, nullString(failed.ServerMsgID), failed.ErrorMessage, time.Now()); err != nil {
		return false, fmt.Errorf("hand over send: %w", err)
	}
	// The next server gets the whole keeping time for its own attempts
	if _, err := tx.Exec(`UPDATE send_messages SET created_at = ? WHERE send_id = ?`, time.Now().UTC(), id); err != nil {
		return false, fmt.Errorf("hand over send: %w", err)
	}
	return true, tx.Commit()
}

// Attempts returns the failed attempts before the current server, oldest first.
func (r *SendRepository) Attempts(sendID string) ([]models.SendAttempt, error) {
	rows, err := r.db.Query(`
		SELECT server_name, COALESCE(server_msg_id, ''), error_message, created_at
		FROM send_attempts WHERE send_id = ? ORDER BY id`, sendID)
	if err != nil {
		return nil, fmt.Errorf("list send attempts: %w", err)
	}
	defer rows.Close()

	var attempts []models.SendAttempt
	for rows.Next() {
		var a models.SendAttempt
		if err := rows.Scan(&a.ServerName, &a.ServerMsgID, &a.ErrorMessage, &a.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan send attempt: %w", err)
		}
		attempts = append(attempts, a)
	}
	return attempts, rows.Err()
}

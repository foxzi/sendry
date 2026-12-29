package models

import "time"

// SendAttempt is a failed delivery of a send through one server, after which
// the send was handed to another server by a delivery rule.
type SendAttempt struct {
	ServerName   string
	ServerMsgID  string
	ErrorMessage string
	CreatedAt    time.Time
}

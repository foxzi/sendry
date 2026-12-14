package repository

import (
	"database/sql"
	"errors"

	"github.com/foxzi/sendry/internal/web/models"
)

// DNSBLRepository stores the last DNSBL check per server address
type DNSBLRepository struct {
	db *sql.DB
}

func NewDNSBLRepository(db *sql.DB) *DNSBLRepository {
	return &DNSBLRepository{db: db}
}

// Save replaces the last check of the server's address
func (r *DNSBLRepository) Save(c *models.DNSBLCheck) error {
	_, err := r.db.Exec(`
		INSERT INTO dnsbl_checks (server_name, ip, result, error, checked_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(server_name, ip) DO UPDATE SET
			result = excluded.result,
			error = excluded.error,
			checked_at = excluded.checked_at`,
		c.ServerName, c.IP, c.Result, c.Error, c.CheckedAt.UTC(),
	)
	return err
}

// Get returns the last check of the address, nil when it was never checked
func (r *DNSBLRepository) Get(serverName, ip string) (*models.DNSBLCheck, error) {
	c := &models.DNSBLCheck{}
	err := r.db.QueryRow(`
		SELECT server_name, ip, result, error, checked_at
		FROM dnsbl_checks WHERE server_name = ? AND ip = ?`, serverName, ip,
	).Scan(&c.ServerName, &c.IP, &c.Result, &c.Error, &c.CheckedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

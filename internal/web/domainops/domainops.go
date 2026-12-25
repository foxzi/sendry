// Package domainops holds the actions on sender domains that the panel pages
// and the MCP tools share: making a DKIM key and deploying a domain to an MTA.
package domainops

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/repository"
	"github.com/foxzi/sendry/internal/web/sendry"
)

// NewDKIMKey generates a key pair with its DNS record. It is not saved, and
// it reaches a server only together with a domain that uses it (see Deploy):
// uploading it earlier would switch the domain to the new selector before its
// DNS record exists.
func NewDKIMKey(domain, selector string) (*models.DKIMKey, error) {
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate RSA key: %w", err)
	}
	public, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		return nil, fmt.Errorf("marshal public key: %w", err)
	}
	return &models.DKIMKey{
		Domain:     domain,
		Selector:   selector,
		PrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(private)})),
		DNSRecord:  "v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(public),
	}, nil
}

// Deployer sends panel domains to the MTA servers.
type Deployer struct {
	Sendry  *sendry.Manager
	Domains *repository.DomainRepository
	DKIM    *repository.DKIMRepository
	Logger  *slog.Logger
}

// Deploy sends a domain to a server and records the result in the deployments
// of the domain. The error is that of the server.
func (d Deployer) Deploy(ctx context.Context, domain *models.Domain, server string) error {
	err := d.send(ctx, domain, server)
	status, errText := "deployed", ""
	if err != nil {
		status, errText = "failed", err.Error()
	}
	if dbErr := d.Domains.CreateDeployment(domain.ID, server, status, domain.ConfigHash(), errText); dbErr != nil {
		d.Logger.Error("failed to record domain deployment", "domain", domain.Domain, "server", server, "error", dbErr)
	}
	return err
}

func (d Deployer) send(ctx context.Context, domain *models.Domain, server string) error {
	client, err := d.Sendry.GetClient(server)
	if err != nil {
		return err
	}

	req := &sendry.DomainCreateRequest{
		Domain:      domain.Domain,
		Mode:        domain.Mode,
		DefaultFrom: domain.DefaultFrom,
		RedirectTo:  domain.RedirectTo,
		BCCTo:       domain.BCCTo,
	}

	if domain.DKIMEnabled && domain.DKIMKeyID != "" {
		key, _ := d.DKIM.GetByID(domain.DKIMKeyID)
		if key == nil {
			d.Logger.Error("DKIM key not found, skipping DKIM for domain", "domain", domain.Domain, "key_id", domain.DKIMKeyID)
		} else if resp, err := client.UploadDKIM(ctx, key.Domain, key.Selector, key.PrivateKey); err != nil {
			d.Logger.Error("failed to deploy DKIM key", "domain", domain.Domain, "error", err)
		} else {
			if err := d.DKIM.CreateDeployment(key.ID, server, "deployed", ""); err != nil {
				d.Logger.Error("failed to record DKIM key deployment", "domain", domain.Domain, "server", server, "error", err)
			}
			req.DKIM = &sendry.DKIMConfig{Enabled: true, Selector: key.Selector, KeyFile: resp.KeyFile}
		}
	}

	// The MTA replaces the whole domain config: without DKIM in the request a
	// server that signs the domain stops signing it. DKIM is on in the panel
	// but there is no key to send (none linked, e.g. after an import, or it
	// could not be uploaded), so do not touch the server.
	if domain.DKIMEnabled && req.DKIM == nil {
		return errors.New("DKIM is enabled but no DKIM key could be deployed; link a key to the domain")
	}

	if domain.RateLimitHour > 0 || domain.RateLimitDay > 0 || domain.RateLimitRecipients > 0 {
		req.RateLimit = &sendry.RateLimitCfg{
			MessagesPerHour:      domain.RateLimitHour,
			MessagesPerDay:       domain.RateLimitDay,
			RecipientsPerMessage: domain.RateLimitRecipients,
		}
	}

	// Try to update first, then create
	_, err = client.UpdateDomain(ctx, domain.Domain, &sendry.DomainUpdateRequest{
		Mode:        req.Mode,
		DefaultFrom: req.DefaultFrom,
		DKIM:        req.DKIM,
		RateLimit:   req.RateLimit,
		RedirectTo:  req.RedirectTo,
		BCCTo:       req.BCCTo,
	})
	if err != nil {
		// Domain doesn't exist, create it
		_, err = client.CreateDomain(ctx, req)
	}
	return err
}

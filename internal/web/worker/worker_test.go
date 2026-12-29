package worker

import (
	"testing"

	"github.com/foxzi/sendry/internal/web/models"
	"github.com/foxzi/sendry/internal/web/sendry"
)

func TestMergeVariables(t *testing.T) {
	cases := []struct {
		name          string
		global        map[string]string
		campaign      map[string]string
		recipientJSON string
		wantKey       string
		want          any
	}{
		{
			name:          "global only",
			global:        map[string]string{"company": "Global Corp"},
			campaign:      nil,
			recipientJSON: "",
			wantKey:       "company",
			want:          "Global Corp",
		},
		{
			name:          "campaign overrides global",
			global:        map[string]string{"company": "Global Corp"},
			campaign:      map[string]string{"company": "Campaign Corp"},
			recipientJSON: "",
			wantKey:       "company",
			want:          "Campaign Corp",
		},
		{
			name:          "recipient overrides all (string)",
			global:        map[string]string{"name": "Global"},
			campaign:      map[string]string{"name": "Campaign"},
			recipientJSON: `{"name": "John"}`,
			wantKey:       "name",
			want:          "John",
		},
		{
			name:          "recipient with array",
			global:        nil,
			campaign:      nil,
			recipientJSON: `{"Items": [{"Name": "A"}, {"Name": "B"}]}`,
			wantKey:       "Items",
			want:          nil,
		},
		{
			name:          "invalid json ignored",
			global:        map[string]string{"name": "Global"},
			campaign:      nil,
			recipientJSON: "invalid json",
			wantKey:       "name",
			want:          "Global",
		},
		{
			name:          "empty recipient json",
			global:        map[string]string{"name": "Global"},
			campaign:      map[string]string{"email": "test@example.com"},
			recipientJSON: "",
			wantKey:       "email",
			want:          "test@example.com",
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := mergeVariables(tt.global, tt.campaign, tt.recipientJSON)
			val, ok := got[tt.wantKey]
			if !ok {
				t.Fatalf("missing key %q", tt.wantKey)
			}
			if tt.want != nil && val != tt.want {
				t.Errorf("mergeVariables()[%s] = %v, want %v", tt.wantKey, val, tt.want)
			}
		})
	}
}

func TestMergeVariables_AllPresent(t *testing.T) {
	global := map[string]string{
		"company":       "Global Corp",
		"support_email": "global@example.com",
	}
	campaign := map[string]string{
		"campaign_name": "Summer Sale",
		"support_email": "campaign@example.com",
	}
	recipientJSON := `{
		"name": "John Doe",
		"order_id": "12345"
	}`

	got := mergeVariables(global, campaign, recipientJSON)

	expectedKeys := []string{"company", "support_email", "campaign_name", "name", "order_id"}
	for _, key := range expectedKeys {
		if _, ok := got[key]; !ok {
			t.Errorf("mergeVariables() missing key %q", key)
		}
	}

	if got["support_email"] != "campaign@example.com" {
		t.Errorf("mergeVariables()[support_email] = %v, want campaign override", got["support_email"])
	}
	if got["name"] != "John Doe" {
		t.Errorf("mergeVariables()[name] = %v, want recipient value", got["name"])
	}
}

func TestMapSendryStatus(t *testing.T) {
	tests := []struct {
		sendryStatus string
		want         string
	}{
		{"pending", "queued"},
		{"queued", "queued"},
		{"processing", "queued"},
		{"sent", "sent"},
		{"delivered", "sent"},
		{"failed", "failed"},
		{"bounced", "failed"},
		{"rejected", "failed"},
		{"unknown", ""},
		{"", ""},
	}

	for _, tt := range tests {
		t.Run(tt.sendryStatus, func(t *testing.T) {
			got := mapSendryStatus(tt.sendryStatus)
			if got != tt.want {
				t.Errorf("mapSendryStatus(%q) = %q, want %q", tt.sendryStatus, got, tt.want)
			}
		})
	}
}

func TestDeliveryUpdate(t *testing.T) {
	const certErr = "MAIL FROM failed: x509: certificate has expired"
	cases := []struct {
		name        string
		item        models.SendJobItem
		status      sendry.StatusResponse
		wantStatus  string
		wantError   string
		wantChanged bool
	}{
		{"deferred keeps queued with error", models.SendJobItem{Status: "queued"}, sendry.StatusResponse{Status: "deferred", LastError: certErr}, "queued", certErr, true},
		{"deferred same error", models.SendJobItem{Status: "queued", Error: certErr}, sendry.StatusResponse{Status: "deferred", LastError: certErr}, "queued", certErr, false},
		{"sending without error", models.SendJobItem{Status: "queued"}, sendry.StatusResponse{Status: "sending"}, "queued", "", false},
		{"delivered clears error", models.SendJobItem{Status: "queued", Error: certErr}, sendry.StatusResponse{Status: "delivered", LastError: certErr}, "sent", "", true},
		{"failed", models.SendJobItem{Status: "queued", Error: certErr}, sendry.StatusResponse{Status: "failed", LastError: "550 5.1.1 User unknown"}, "failed", "550 5.1.1 User unknown", true},
		{"unknown status", models.SendJobItem{Status: "queued"}, sendry.StatusResponse{Status: "weird"}, "", "", false},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			status, errMsg, changed := deliveryUpdate(tt.item.Status, tt.item.Error, &tt.status)
			if changed != tt.wantChanged || (changed && (status != tt.wantStatus || errMsg != tt.wantError)) {
				t.Errorf("deliveryUpdate() = (%q, %q, %v), want (%q, %q, %v)",
					status, errMsg, changed, tt.wantStatus, tt.wantError, tt.wantChanged)
			}
		})
	}
}

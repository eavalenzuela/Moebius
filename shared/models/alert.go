package models

import "encoding/json"

type AlertRule struct {
	ID        string          `json:"id"`
	TenantID  string          `json:"tenant_id"`
	Name      string          `json:"name"`
	Condition json.RawMessage `json:"condition"`
	Channels  *AlertChannels  `json:"channels"`
	Enabled   bool            `json:"enabled"`
}

type AlertChannels struct {
	Webhooks []string `json:"webhooks,omitempty"`
	Emails   []string `json:"emails,omitempty"`

	// WebhookSecret, when set, is used to sign webhook payloads with
	// HMAC-SHA256; the signature is sent as
	// "X-Moebius-Signature: sha256=<hex>" so receivers can authenticate
	// the alert source.
	WebhookSecret string `json:"webhook_secret,omitempty"`
}

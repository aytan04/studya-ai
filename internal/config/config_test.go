package config

import (
	"strings"
	"testing"
)

func TestValidateJWTSecrets(t *testing.T) {
	long := strings.Repeat("a", minSecretLength)
	other := strings.Repeat("b", minSecretLength)

	tests := []struct {
		name            string
		access, refresh string
		wantErr         bool
	}{
		{"long and different", long, other, false},
		{"access too short", long[1:], other, true},
		{"refresh too short", long, other[1:], true},
		{"same secret twice", long, long, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{JWTAccessSecret: tt.access, JWTRefreshSecret: tt.refresh}
			if err := c.validate(); (err != nil) != tt.wantErr {
				t.Errorf("validate() = %v, want error: %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateProductionSettings(t *testing.T) {
	const suffix = " must be set when APP_ENV=production"

	tests := []struct {
		name                          string
		appEnv                        string
		brevoKey, fromEmail, clientID string
		wantErr                       string // "" for no error
	}{
		{"production, all set", "production", "key", "noreply@example.com", "client-id", ""},
		{"production, no Google client ID", "production", "key", "noreply@example.com", "", "GOOGLE_CLIENT_ID" + suffix},
		{"production, none set", "production", "", "", "", "BREVO_API_KEY, MAIL_FROM_EMAIL, GOOGLE_CLIENT_ID" + suffix},
		{"development, none set", "development", "", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &Config{
				AppEnv:           tt.appEnv,
				JWTAccessSecret:  strings.Repeat("a", minSecretLength),
				JWTRefreshSecret: strings.Repeat("b", minSecretLength),
				BrevoAPIKey:      tt.brevoKey,
				MailFromEmail:    tt.fromEmail,
				GoogleClientID:   tt.clientID,
			}
			var got string
			if err := c.validate(); err != nil {
				got = err.Error()
			}
			if got != tt.wantErr {
				t.Errorf("validate() = %q, want %q", got, tt.wantErr)
			}
		})
	}
}

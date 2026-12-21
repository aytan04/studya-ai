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

// validConfig passes validate, in production too; each test below changes one setting.
func validConfig(production bool) *Config {
	appEnv := "development"
	if production {
		appEnv = "production"
	}
	return &Config{
		AppEnv:           appEnv,
		JWTAccessSecret:  strings.Repeat("a", minSecretLength),
		JWTRefreshSecret: strings.Repeat("b", minSecretLength),
		BrevoAPIKey:      "key",
		MailFromEmail:    "noreply@example.com",
		GoogleClientID:   "client-id",
	}
}

func TestValidateAllowedOrigins(t *testing.T) {
	const (
		wildcard = `ALLOWED_ORIGINS must not contain "*": requests carry credentials, so list each origin`
		format   = ` must be scheme://host[:port] with scheme http or https, and no path or trailing "/"`
	)

	tests := []struct {
		name       string
		production bool
		origins    []string
		wantErr    string // "" for no error
	}{
		{"the default", false, []string{"http://localhost:5173"}, ""},
		{"several, with ports and IPs", false, []string{"http://localhost:5173", "http://127.0.0.1:3000", "http://[::1]:5173", "https://studya.app"}, ""},
		{"production, https", true, []string{"https://studya.app", "https://www.studya.app:8443"}, ""},
		{"wildcard", false, []string{"*"}, wildcard},
		{"wildcard subdomain", false, []string{"https://*.studya.app"}, wildcard},
		{"trailing slash", false, []string{"https://studya.app/"}, `ALLOWED_ORIGINS: "https://studya.app/"` + format},
		{"path", false, []string{"https://studya.app/login"}, `ALLOWED_ORIGINS: "https://studya.app/login"` + format},
		{"query", false, []string{"https://studya.app?x=1"}, `ALLOWED_ORIGINS: "https://studya.app?x=1"` + format},
		{"no scheme", false, []string{"studya.app"}, `ALLOWED_ORIGINS: "studya.app"` + format},
		{"host and port, no scheme", false, []string{"localhost:5173"}, `ALLOWED_ORIGINS: "localhost:5173"` + format},
		{"other scheme", false, []string{"ftp://studya.app"}, `ALLOWED_ORIGINS: "ftp://studya.app"` + format},
		{"no host", false, []string{"https://"}, `ALLOWED_ORIGINS: "https://"` + format},
		{"space after a comma", false, []string{"http://localhost:5173", " https://studya.app"}, `ALLOWED_ORIGINS: " https://studya.app"` + format},
		{"empty, after a trailing comma", false, []string{"http://localhost:5173", ""}, `ALLOWED_ORIGINS: ""` + format},
		{"production, http", true, []string{"https://studya.app", "http://localhost:5173"}, `ALLOWED_ORIGINS: "http://localhost:5173" must be https when APP_ENV=production`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(tt.production)
			c.AllowedOrigins = tt.origins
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

func TestValidateTrustedProxies(t *testing.T) {
	const suffix = " must be an IP address or a CIDR range such as 10.0.0.0/8"

	tests := []struct {
		name    string
		proxies []string
		wantErr string // "" for no error
	}{
		{"none", nil, ""},
		{"IPs", []string{"127.0.0.1", "::1"}, ""},
		{"CIDR ranges", []string{"10.0.0.0/8", "172.16.0.0/12", "fd00::/8"}, ""},
		{"host name", []string{"localhost"}, `TRUSTED_PROXIES: "localhost"` + suffix},
		{"bad prefix length", []string{"10.0.0.0/33"}, `TRUSTED_PROXIES: "10.0.0.0/33"` + suffix},
		{"space after a comma", []string{"10.0.0.0/8", " 172.16.0.0/12"}, `TRUSTED_PROXIES: " 172.16.0.0/12"` + suffix},
		{"empty, after a trailing comma", []string{"10.0.0.0/8", ""}, `TRUSTED_PROXIES: ""` + suffix},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(false)
			c.TrustedProxies = tt.proxies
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

package config

import (
	"errors"
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

type Config struct {
	AppEnv string `env:"APP_ENV" envDefault:"development"`
	Port   string `env:"PORT" envDefault:"3000"`

	DatabaseURL string `env:"DATABASE_URL,required,notEmpty"`
	RedisURL    string `env:"REDIS_URL,required,notEmpty"`

	// Auth. Load also checks that the two secrets are long enough and different.
	JWTAccessSecret  string        `env:"JWT_ACCESS_SECRET,required,notEmpty"`
	JWTRefreshSecret string        `env:"JWT_REFRESH_SECRET,required,notEmpty"`
	JWTAccessTTL     time.Duration `env:"JWT_ACCESS_TTL" envDefault:"15m"`
	JWTRefreshTTL    time.Duration `env:"JWT_REFRESH_TTL" envDefault:"168h"`
	PasswordResetTTL time.Duration `env:"PASSWORD_RESET_TTL" envDefault:"30m"`

	// Google sign-in (OAuth client ID). Load requires it in production.
	GoogleClientID string `env:"GOOGLE_CLIENT_ID"`

	// Frontend. Load checks that each of AllowedOrigins is exactly
	// scheme://host[:port] (no "*", no path or trailing "/"), and https in production.
	FrontendURL    string   `env:"FRONTEND_URL" envDefault:"http://localhost:5173"`
	AllowedOrigins []string `env:"ALLOWED_ORIGINS" envSeparator:"," envDefault:"http://localhost:5173"`
	CookieDomain   string   `env:"COOKIE_DOMAIN"`

	// Rate limiting (internal/ratelimit) counts requests per client IP, and per
	// user on signed-in routes. gin takes the client IP from X-Forwarded-For
	// only on requests from TrustedProxies: IPs or CIDR ranges, which Load
	// checks. Empty trusts none, so behind a proxy (Render, Railway, Nginx)
	// every user would have the proxy's IP: set its ranges in production.
	TrustedProxies   []string `env:"TRUSTED_PROXIES" envSeparator:","`
	RateLimitEnabled bool     `env:"RATE_LIMIT_ENABLED" envDefault:"true"`

	// AI (Day 11). GeminiAPIKey is the API key from Google AI Studio. Load
	// requires it in production. In development it may be empty: then the
	// Gemini steps are skipped, and only text files get their text.
	// GeminiModel is a stable model of the free tier: preview models have
	// stricter limits, and Google shuts them down sooner. AIWorkers is how
	// many files the processor works on at the same time. Load checks both.
	GeminiAPIKey string `env:"GEMINI_API_KEY"`
	GeminiModel  string `env:"GEMINI_MODEL" envDefault:"gemini-3.1-flash-lite"`
	AIWorkers    int    `env:"AI_WORKERS" envDefault:"2"`
	// AIProvider is who answers the AI features: AIProviderGemini, or
	// AIProviderFake, a stand-in for development (package ai/fakeai) that
	// makes up its answers after a second and never calls Gemini, so the
	// frontend can be built without using the free tier's quota. Load
	// refuses "fake" in production, and any other value always.
	AIProvider string `env:"AI_PROVIDER" envDefault:"gemini"`

	// Mail (Day 5). Load requires the API key and the sender in production.
	BrevoAPIKey   string `env:"BREVO_API_KEY"`
	MailFromEmail string `env:"MAIL_FROM_EMAIL"` // must be a sender verified in Brevo
	MailFromName  string `env:"MAIL_FROM_NAME" envDefault:"Studya"`

	// Contact form (Day 19). ContactToEmail is the inbox that gets the
	// messages of POST /contact: one email address, which Load checks, and
	// requires in production. In development it may be empty: then the
	// messages are saved, and not sent.
	ContactToEmail string `env:"CONTACT_TO_EMAIL"`

	// Uploads (Day 10). UploadDir is the folder where uploaded files are saved:
	// storage.NewLocalStorage creates it at startup. Never serve this folder as
	// static files: a file must only reach a user through a route that checks
	// they may see it. MaxUploadMB is the most one uploaded file may hold, in MB
	// (1 MB = 1,048,576 bytes). Load checks both.
	UploadDir   string `env:"UPLOAD_DIR" envDefault:"./uploads"`
	MaxUploadMB int64  `env:"MAX_UPLOAD_MB" envDefault:"20"`

	// WebSocket (Day 17). WSMaxConnsPerUser is how many sockets one user may
	// have open at the same time, WSMaxConns how many the server holds in
	// all: past either, a new socket is closed with 4429. WSSessionCheck is
	// how often an open socket asks the blocklist whether its access token
	// was revoked (a logout). Load checks all three.
	WSMaxConnsPerUser int           `env:"WS_MAX_CONNS_PER_USER" envDefault:"5"`
	WSMaxConns        int           `env:"WS_MAX_CONNS" envDefault:"1000"`
	WSSessionCheck    time.Duration `env:"WS_SESSION_CHECK" envDefault:"60s"`

	// Monitoring (Day 19), with Sentry (package observability). Without a
	// SentryDSN, Sentry is off and nothing is sent. SentryTracesSampleRate
	// is the share of requests measured as transactions, from 0 (none, the
	// default: a free plan has few) to 1 (all); Load checks it.
	SentryDSN              string  `env:"SENTRY_DSN"`
	SentryTracesSampleRate float64 `env:"SENTRY_TRACES_SAMPLE_RATE" envDefault:"0"`

	// Swagger UI (Day 19) at GET /swagger/index.html: the API's docs, which
	// swag makes from the handlers' comments (internal/docs). SWAGGER_ENABLED
	// left out or empty: on when APP_ENV=development, off otherwise (Load
	// decides, see swaggerByDefault).
	SwaggerEnabled bool `env:"SWAGGER_ENABLED"`
}

// Load reads the environment. It fails if a required variable is missing.
func Load() (*Config, error) {
	cfg := &Config{}
	if err := env.Parse(cfg); err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if v, ok := os.LookupEnv("SWAGGER_ENABLED"); !ok || v == "" {
		cfg.SwaggerEnabled = swaggerByDefault(cfg.AppEnv)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return cfg, nil
}

// swaggerByDefault is SWAGGER_ENABLED when it is left out or empty: Swagger
// UI only in development. Anywhere else it would show every route to anyone,
// so it must be asked for.
func swaggerByDefault(appEnv string) bool {
	return appEnv == "development"
}

// minSecretLength keeps the HS256 secrets out of brute-force reach.
const minSecretLength = 32

// validate checks what the env tags cannot express.
func (c *Config) validate() error {
	// First, so that its message is the one you see: the fake AI must never
	// reach production, even when other settings are missing as well.
	if err := validateAIProvider(c.AIProvider, c.IsProduction()); err != nil {
		return err
	}
	if len(c.JWTAccessSecret) < minSecretLength || len(c.JWTRefreshSecret) < minSecretLength {
		return fmt.Errorf("JWT_ACCESS_SECRET and JWT_REFRESH_SECRET must be at least %d characters", minSecretLength)
	}
	// With one shared secret, a refresh token (valid for days) would pass as an access token.
	if c.JWTAccessSecret == c.JWTRefreshSecret {
		return errors.New("JWT_ACCESS_SECRET and JWT_REFRESH_SECRET must be different")
	}
	// Mail, the contact inbox, Google sign-in and Gemini may be unset in
	// development. In production, fail here at startup rather than at the
	// first email, contact message, Google sign-in or upload.
	if c.IsProduction() {
		var missing []string
		for _, v := range []struct{ name, value string }{
			{"BREVO_API_KEY", c.BrevoAPIKey},
			{"MAIL_FROM_EMAIL", c.MailFromEmail},
			{"CONTACT_TO_EMAIL", c.ContactToEmail},
			{"GOOGLE_CLIENT_ID", c.GoogleClientID},
			{"GEMINI_API_KEY", c.GeminiAPIKey},
		} {
			if v.value == "" {
				missing = append(missing, v.name)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%s must be set when APP_ENV=production", strings.Join(missing, ", "))
		}
	}
	if err := validateContactInbox(c.ContactToEmail); err != nil {
		return err
	}
	if err := validateAllowedOrigins(c.AllowedOrigins, c.IsProduction()); err != nil {
		return err
	}
	if err := validateTrustedProxies(c.TrustedProxies); err != nil {
		return err
	}
	if err := validateAI(c.GeminiModel, c.AIWorkers); err != nil {
		return err
	}
	if err := validateWS(c.WSMaxConnsPerUser, c.WSMaxConns, c.WSSessionCheck); err != nil {
		return err
	}
	if err := validateSentry(c.SentryTracesSampleRate); err != nil {
		return err
	}
	return validateUploads(c.UploadDir, c.MaxUploadMB)
}

// validateSentry checks SENTRY_TRACES_SAMPLE_RATE: a share, from 0 to 1.
// Written this way round, NaN fails too.
func validateSentry(tracesSampleRate float64) error {
	if !(tracesSampleRate >= 0 && tracesSampleRate <= 1) {
		return fmt.Errorf("SENTRY_TRACES_SAMPLE_RATE must be between 0 and 1, got %v", tracesSampleRate)
	}
	return nil
}

// validateContactInbox checks CONTACT_TO_EMAIL: empty, or one email address
// written as it is, such as team@example.com, with no name and no spaces
// around it. A typo would make every message of the contact form fail, one
// by one, so it stops the server at startup instead.
func validateContactInbox(addr string) error {
	if addr == "" {
		return nil
	}
	if parsed, err := mail.ParseAddress(addr); err != nil || parsed.Address != addr {
		return fmt.Errorf("CONTACT_TO_EMAIL: %q must be one email address, such as team@example.com", addr)
	}
	return nil
}

// The values of AI_PROVIDER.
const (
	AIProviderGemini = "gemini"
	AIProviderFake   = "fake"
)

// validateAIProvider checks AI_PROVIDER. The fake makes up every AI answer,
// so production must never run on it.
func validateAIProvider(provider string, production bool) error {
	switch provider {
	case AIProviderGemini:
		return nil
	case AIProviderFake:
		if production {
			return errors.New("AI_PROVIDER=fake makes up the AI's answers: it is for development, and refused when APP_ENV=production")
		}
		return nil
	}
	return fmt.Errorf("AI_PROVIDER must be %s or %s, got %q", AIProviderGemini, AIProviderFake, provider)
}

// maxAIWorkers is the largest AI_WORKERS that Load takes. The free tier
// allows only a few requests a minute, so more workers would only reach its
// limits sooner.
const maxAIWorkers = 10

// validateAI checks the AI settings. As with UPLOAD_DIR, an empty
// GEMINI_MODEL= gets the default, so model is only empty here when it is
// made of spaces.
func validateAI(model string, workers int) error {
	if strings.TrimSpace(model) == "" {
		return errors.New("GEMINI_MODEL must not be empty")
	}
	if workers < 1 || workers > maxAIWorkers {
		return fmt.Errorf("AI_WORKERS must be between 1 and %d, got %d", maxAIWorkers, workers)
	}
	return nil
}

// validateAllowedOrigins checks that each origin is written exactly as a browser
// sends it in the Origin header, so the two can be compared as strings.
func validateAllowedOrigins(origins []string, production bool) error {
	for _, origin := range origins {
		// These origins may send credentials (the refresh cookie). A wildcard would
		// let any site send signed-in requests, and browsers refuse "*" with
		// credentials anyway.
		if strings.Contains(origin, "*") {
			return errors.New(`ALLOWED_ORIGINS must not contain "*": requests carry credentials, so list each origin`)
		}
		// Rebuilt from its scheme and host, an origin with anything more (a path,
		// a trailing "/", a query) comes out different.
		u, err := url.Parse(origin)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
			u.Scheme+"://"+u.Host != origin {
			return fmt.Errorf(`ALLOWED_ORIGINS: %q must be scheme://host[:port] with scheme http or https, and no path or trailing "/"`, origin)
		}
		if production && u.Scheme != "https" {
			return fmt.Errorf("ALLOWED_ORIGINS: %q must be https when APP_ENV=production", origin)
		}
	}
	return nil
}

// validateTrustedProxies checks each proxy as gin's SetTrustedProxies parses
// it, an IP address or a CIDR range, so that NewRouter cannot fail on it.
func validateTrustedProxies(proxies []string) error {
	for _, proxy := range proxies {
		if _, _, err := net.ParseCIDR(proxy); err != nil && net.ParseIP(proxy) == nil {
			return fmt.Errorf("TRUSTED_PROXIES: %q must be an IP address or a CIDR range such as 10.0.0.0/8", proxy)
		}
	}
	return nil
}

// The largest WebSocket limits that Load takes. Each open socket holds
// three goroutines and a buffer of messages, so a typo must not let one
// user open thousands.
const (
	maxWSConnsPerUser = 100
	maxWSConns        = 100000
)

// validateWS checks the WebSocket settings.
func validateWS(perUser, total int, sessionCheck time.Duration) error {
	if perUser < 1 || perUser > maxWSConnsPerUser {
		return fmt.Errorf("WS_MAX_CONNS_PER_USER must be between 1 and %d, got %d", maxWSConnsPerUser, perUser)
	}
	if total < 1 || total > maxWSConns {
		return fmt.Errorf("WS_MAX_CONNS must be between 1 and %d, got %d", maxWSConns, total)
	}
	// An access token lives minutes: a check rarer than an hour would let a
	// logged-out socket stay open long after the logout.
	if sessionCheck < time.Second || sessionCheck > time.Hour {
		return fmt.Errorf("WS_SESSION_CHECK must be between 1s and 1h, got %v", sessionCheck)
	}
	return nil
}

// maxUploadMBLimit is the largest MAX_UPLOAD_MB that Load takes. Without a top,
// a typo like 20000 would let one upload send 20 GB.
const maxUploadMBLimit = 1024

// validateUploads checks the upload settings. An empty UPLOAD_DIR= never gets
// here: the env library then uses the default, ./uploads. So dir is only empty
// here when it is made of spaces.
func validateUploads(dir string, maxMB int64) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("UPLOAD_DIR must not be empty")
	}
	if maxMB < 1 || maxMB > maxUploadMBLimit {
		return fmt.Errorf("MAX_UPLOAD_MB must be between 1 and %d, got %d", maxUploadMBLimit, maxMB)
	}
	return nil
}

func (c *Config) IsProduction() bool {
	return c.AppEnv == "production"
}

// MaxUploadBytes is MaxUploadMB in bytes: the most one uploaded file may hold.
func (c *Config) MaxUploadBytes() int64 {
	return c.MaxUploadMB * 1024 * 1024
}

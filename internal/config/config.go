package config
 
import (
	"errors"
	"fmt"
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
 
	FrontendURL    string   `env:"FRONTEND_URL" envDefault:"http://localhost:5173"`
	AllowedOrigins []string `env:"ALLOWED_ORIGINS" envSeparator:"," envDefault:"http://localhost:5173"`
	CookieDomain   string   `env:"COOKIE_DOMAIN"`
 
	// AI (used from Day 11).
	GeminiAPIKey string `env:"GEMINI_API_KEY"`
	GeminiModel  string `env:"GEMINI_MODEL" envDefault:"gemini-3.1-flash-lite-preview"`
 
	// Mail (Day 5). Load requires the API key and the sender in production.
	BrevoAPIKey   string `env:"BREVO_API_KEY"`
	MailFromEmail string `env:"MAIL_FROM_EMAIL"` // must be a sender verified in Brevo
	MailFromName  string `env:"MAIL_FROM_NAME" envDefault:"Studya"`

	// Monitoring (Day 19), uploads (Day 10).
	SentryDSN string `env:"SENTRY_DSN"`
	UploadDir string `env:"UPLOAD_DIR" envDefault:"./uploads"`
}
 
// Load reads the environment. It fails if a required variable is missing.
func Load() (*Config, error) {
	cfg := &Config{}
	if err := env.Parse(cfg); err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return cfg, nil
}

// minSecretLength keeps the HS256 secrets out of brute-force reach.
const minSecretLength = 32

// validate checks what the env tags cannot express.
func (c *Config) validate() error {
	if len(c.JWTAccessSecret) < minSecretLength || len(c.JWTRefreshSecret) < minSecretLength {
		return fmt.Errorf("JWT_ACCESS_SECRET and JWT_REFRESH_SECRET must be at least %d characters", minSecretLength)
	}
	// With one shared secret, a refresh token (valid for days) would pass as an access token.
	if c.JWTAccessSecret == c.JWTRefreshSecret {
		return errors.New("JWT_ACCESS_SECRET and JWT_REFRESH_SECRET must be different")
	}
	// Mail and Google sign-in may be unset in development. In production, fail
	// here at startup rather than at the first email or Google sign-in.
	if c.IsProduction() {
		var missing []string
		for _, v := range []struct{ name, value string }{
			{"BREVO_API_KEY", c.BrevoAPIKey},
			{"MAIL_FROM_EMAIL", c.MailFromEmail},
			{"GOOGLE_CLIENT_ID", c.GoogleClientID},
		} {
			if v.value == "" {
				missing = append(missing, v.name)
			}
		}
		if len(missing) > 0 {
			return fmt.Errorf("%s must be set when APP_ENV=production", strings.Join(missing, ", "))
		}
	}
	return nil
}
 
func (c *Config) IsProduction() bool {
	return c.AppEnv == "production"
}
 
package config
 
import (
	"errors"
	"fmt"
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
 
	FrontendURL    string   `env:"FRONTEND_URL" envDefault:"http://localhost:5173"`
	AllowedOrigins []string `env:"ALLOWED_ORIGINS" envSeparator:"," envDefault:"http://localhost:5173"`
	CookieDomain   string   `env:"COOKIE_DOMAIN"`
 
	// AI (used from Day 11).
	GeminiAPIKey string `env:"GEMINI_API_KEY"`
	GeminiModel  string `env:"GEMINI_MODEL" envDefault:"gemini-3.1-flash-lite-preview"`
 
	// Mail (Day 5), monitoring (Day 19), uploads (Day 10).
	BrevoAPIKey string `env:"BREVO_API_KEY"`
	SentryDSN   string `env:"SENTRY_DSN"`
	UploadDir   string `env:"UPLOAD_DIR" envDefault:"./uploads"`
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
	return nil
}
 
func (c *Config) IsProduction() bool {
	return c.AppEnv == "production"
}
 
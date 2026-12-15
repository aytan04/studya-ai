package config
 
import (
	"fmt"
	"time"
 
	"github.com/caarlos0/env/v11"
)
 
type Config struct {
	AppEnv string `env:"APP_ENV" envDefault:"development"`
	Port   string `env:"PORT" envDefault:"3000"`
 
	DatabaseURL string `env:"DATABASE_URL,required,notEmpty"`
	RedisURL    string `env:"REDIS_URL,required,notEmpty"`
 
	// Auth (used from Day 3). Make the secrets required on Day 3.
	JWTAccessSecret  string        `env:"JWT_ACCESS_SECRET"`
	JWTRefreshSecret string        `env:"JWT_REFRESH_SECRET"`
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
	return cfg, nil
}
 
func (c *Config) IsProduction() bool {
	return c.AppEnv == "production"
}
 
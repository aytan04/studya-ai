package config

import (
	"maps"
	"math"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caarlos0/env/v11"
)

// envNames are the environment variables that Config reads: the names in
// its env tags, in the order of its fields.
func envNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for field := range reflect.TypeFor[Config]().Fields() {
		tag, ok := field.Tag.Lookup("env")
		if !ok {
			t.Fatalf("Config.%s has no env tag", field.Name)
		}
		names = append(names, strings.Split(tag, ",")[0])
	}
	return names
}

// composeOnly are the variables of .env.example that docker-compose.yml
// reads, and the server does not.
var composeOnly = []string{"REDIS_PASSWORD"}

// .env.example lists each variable that Config reads, once, and nothing
// else (a NAME=value line) but composeOnly, so that it never falls behind
// the code.
func TestEnvExampleListsEveryVariable(t *testing.T) {
	b, err := os.ReadFile("../../.env.example")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]int{}
	for line := range strings.Lines(string(b)) {
		line = strings.TrimSpace(line) // a checkout with CRLF ends each line with \r
		if name, _, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
			listed[name]++
		}
	}
	for _, name := range append(envNames(t), composeOnly...) {
		if listed[name] != 1 {
			t.Errorf(".env.example has %s %d times, want once", name, listed[name])
		}
		delete(listed, name)
	}
	for name := range listed {
		t.Errorf(".env.example has %s, which config does not read", name)
	}
}

// What composeOnly lists, config really does not read: a variable that it
// came to read would be listed twice.
func TestComposeOnlyIsNotConfig(t *testing.T) {
	for _, name := range composeOnly {
		if slices.Contains(envNames(t), name) {
			t.Errorf("config reads %s: take it out of composeOnly", name)
		}
	}
}

// Load reads the environment and checks it, and says "load config:" in
// front of what it refuses. Every variable that the shell running the test
// may have set is unset first, and put back when the test ends.
func TestLoad(t *testing.T) {
	for _, name := range envNames(t) {
		t.Setenv(name, "") // remembers the shell's value, to put it back
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DATABASE_URL", "postgres://localhost:5432/study")
	t.Setenv("REDIS_URL", "redis://localhost:6379/0")
	t.Setenv("JWT_ACCESS_SECRET", strings.Repeat("a", minSecretLength))
	t.Setenv("JWT_REFRESH_SECRET", strings.Repeat("b", minSecretLength))
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load = %v", err)
	}
	if cfg.AppEnv != "development" || cfg.Port != "3000" || cfg.AIProvider != AIProviderGemini || cfg.MaxUploadMB != 20 ||
		cfg.WSMaxConnsPerUser != 5 || cfg.WSMaxConns != 1000 || cfg.WSSessionCheck != time.Minute {
		t.Errorf("Load = %+v, want the defaults", cfg)
	}

	t.Setenv("AI_PROVIDER", "openai")
	if _, err := Load(); err == nil || err.Error() != `load config: AI_PROVIDER must be gemini or fake, got "openai"` {
		t.Errorf("a value that validate refuses: %v", err)
	}
	t.Setenv("DATABASE_URL", "")
	if _, err := Load(); err == nil || !strings.HasPrefix(err.Error(), "load config: ") || !strings.Contains(err.Error(), "DATABASE_URL") {
		t.Errorf("an empty DATABASE_URL: %v", err)
	}
}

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
			c := validConfig(false)
			c.JWTAccessSecret, c.JWTRefreshSecret = tt.access, tt.refresh
			if err := c.validate(); (err != nil) != tt.wantErr {
				t.Errorf("validate() = %v, want error: %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateProductionSettings(t *testing.T) {
	const suffix = " must be set when APP_ENV=production"

	tests := []struct {
		name                                     string
		appEnv                                   string
		brevoKey, fromEmail, clientID, geminiKey string
		wantErr                                  string // "" for no error
	}{
		{"production, all set", "production", "key", "noreply@example.com", "client-id", "gemini-key", ""},
		{"production, no Google client ID", "production", "key", "noreply@example.com", "", "gemini-key", "GOOGLE_CLIENT_ID" + suffix},
		{"production, no Gemini key", "production", "key", "noreply@example.com", "client-id", "", "GEMINI_API_KEY" + suffix},
		{"production, none set", "production", "", "", "", "", "BREVO_API_KEY, MAIL_FROM_EMAIL, GOOGLE_CLIENT_ID, GEMINI_API_KEY" + suffix},
		{"development, none set", "development", "", "", "", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(false)
			c.AppEnv = tt.appEnv
			c.BrevoAPIKey, c.MailFromEmail, c.GoogleClientID = tt.brevoKey, tt.fromEmail, tt.clientID
			c.GeminiAPIKey = tt.geminiKey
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

// CONTACT_TO_EMAIL may be empty in development only, and must be one email
// address as it is: with a name, a space or a second address, every message
// of the contact form would fail.
func TestValidateContactInbox(t *testing.T) {
	const want = ` must be one email address, such as team@example.com`
	tests := []struct {
		name       string
		production bool
		inbox      string
		wantErr    string // "" for no error
	}{
		{"set", true, "team@example.com", ""},
		{"unset in development: the messages are saved, not sent", false, "", ""},
		{"unset in production", true, "", "CONTACT_TO_EMAIL must be set when APP_ENV=production"},
		{"with a name", false, "Team <team@example.com>", `CONTACT_TO_EMAIL: "Team <team@example.com>"` + want},
		{"in angle brackets", false, "<team@example.com>", `CONTACT_TO_EMAIL: "<team@example.com>"` + want},
		{"two addresses", false, "a@example.com,b@example.com", `CONTACT_TO_EMAIL: "a@example.com,b@example.com"` + want},
		{"a space in front", false, " team@example.com", `CONTACT_TO_EMAIL: " team@example.com"` + want},
		{"not an address", false, "team", `CONTACT_TO_EMAIL: "team"` + want},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(tt.production)
			c.ContactToEmail = tt.inbox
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

// loadWith runs Load with the shell's variables put aside, only the four
// required ones set, and then vars.
func loadWith(t *testing.T, vars map[string]string) (*Config, error) {
	t.Helper()
	for _, name := range envNames(t) {
		t.Setenv(name, "") // remembers the shell's value, to put it back
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("DATABASE_URL", "postgres://localhost:5432/study")
	t.Setenv("REDIS_URL", "redis://localhost:6379/0")
	t.Setenv("JWT_ACCESS_SECRET", strings.Repeat("a", minSecretLength))
	t.Setenv("JWT_REFRESH_SECRET", strings.Repeat("b", minSecretLength))
	for k, v := range vars {
		t.Setenv(k, v)
	}
	return Load()
}

// SWAGGER_ENABLED left out or empty: Swagger UI only in development (the
// default APP_ENV). true or false wins, in production too; anything else
// stops Load.
func TestSwaggerEnabled(t *testing.T) {
	production := map[string]string{
		"APP_ENV": "production", "BREVO_API_KEY": "key", "MAIL_FROM_EMAIL": "noreply@example.com",
		"CONTACT_TO_EMAIL": "team@example.com", "GOOGLE_CLIENT_ID": "client-id", "GEMINI_API_KEY": "gemini-key",
		"ALLOWED_ORIGINS": "https://studya.app",
	}
	productionWith := maps.Clone(production)
	productionWith["SWAGGER_ENABLED"] = "true"
	for _, tt := range []struct {
		name string
		vars map[string]string
		want bool
	}{
		{"APP_ENV left out: development", nil, true},
		{"development, left out", map[string]string{"APP_ENV": "development"}, true},
		{"development, empty", map[string]string{"APP_ENV": "development", "SWAGGER_ENABLED": ""}, true},
		{"development, false", map[string]string{"APP_ENV": "development", "SWAGGER_ENABLED": "false"}, false},
		{"staging, left out", map[string]string{"APP_ENV": "staging"}, false},
		{"production, left out", production, false},
		{"production, true", productionWith, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadWith(t, tt.vars)
			if err != nil {
				t.Fatalf("Load = %v", err)
			}
			if cfg.SwaggerEnabled != tt.want {
				t.Errorf("SwaggerEnabled = %v, want %v", cfg.SwaggerEnabled, tt.want)
			}
		})
	}
	if _, err := loadWith(t, map[string]string{"SWAGGER_ENABLED": "yes"}); err == nil || !strings.Contains(err.Error(), `"yes"`) {
		t.Errorf(`SWAGGER_ENABLED=yes: Load = %v, want an error`, err)
	}
}

// Without SENTRY_DSN, Sentry is off; SENTRY_TRACES_SAMPLE_RATE is 0, left
// out or empty: a free Sentry plan has a small quota for transactions.
func TestSentrySettingsDefaults(t *testing.T) {
	required := map[string]string{
		"DATABASE_URL":       "postgres://localhost:5432/study",
		"REDIS_URL":          "redis://localhost:6379/0",
		"JWT_ACCESS_SECRET":  strings.Repeat("a", minSecretLength),
		"JWT_REFRESH_SECRET": strings.Repeat("b", minSecretLength),
	}
	for _, tt := range []struct {
		name string
		vars map[string]string
		dsn  string
		rate float64
	}{
		{"left out", nil, "", 0},
		{"set to nothing", map[string]string{"SENTRY_DSN": "", "SENTRY_TRACES_SAMPLE_RATE": ""}, "", 0},
		{"set", map[string]string{"SENTRY_DSN": "https://key@o1.ingest.sentry.io/2", "SENTRY_TRACES_SAMPLE_RATE": "0.25"}, "https://key@o1.ingest.sentry.io/2", 0.25},
	} {
		vars := maps.Clone(required)
		maps.Copy(vars, tt.vars)
		var c Config
		if err := env.ParseWithOptions(&c, env.Options{Environment: vars}); err != nil {
			t.Fatalf("%s: parse: %v", tt.name, err)
		}
		if c.SentryDSN != tt.dsn || c.SentryTracesSampleRate != tt.rate {
			t.Errorf("%s: got %q, %v; want %q, %v", tt.name, c.SentryDSN, c.SentryTracesSampleRate, tt.dsn, tt.rate)
		}
	}
}

// SENTRY_TRACES_SAMPLE_RATE is a share: from 0 (no transactions, the
// default) to 1 (all of them).
func TestValidateSentry(t *testing.T) {
	for _, tt := range []struct {
		rate float64
		ok   bool
	}{
		{0, true}, {0.25, true}, {1, true},
		{-0.1, false}, {1.5, false}, {math.NaN(), false},
	} {
		c := validConfig(true)
		c.SentryTracesSampleRate = tt.rate
		err := c.validate()
		if (err == nil) != tt.ok {
			t.Errorf("SENTRY_TRACES_SAMPLE_RATE=%v: validate() = %v, want ok: %v", tt.rate, err, tt.ok)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "SENTRY_TRACES_SAMPLE_RATE must be between 0 and 1") {
			t.Errorf("SENTRY_TRACES_SAMPLE_RATE=%v: the error %q does not name the setting", tt.rate, err)
		}
	}
}

// validConfig passes validate, in production too; each test changes the
// settings it checks.
func validConfig(production bool) *Config {
	appEnv := "development"
	if production {
		appEnv = "production"
	}
	return &Config{
		AppEnv:            appEnv,
		JWTAccessSecret:   strings.Repeat("a", minSecretLength),
		JWTRefreshSecret:  strings.Repeat("b", minSecretLength),
		BrevoAPIKey:       "key",
		MailFromEmail:     "noreply@example.com",
		ContactToEmail:    "team@example.com",
		GoogleClientID:    "client-id",
		GeminiAPIKey:      "gemini-key",
		GeminiModel:       "gemini-3.1-flash-lite",
		AIWorkers:         2,
		AIProvider:        AIProviderGemini,
		UploadDir:         "./uploads",
		MaxUploadMB:       20,
		WSMaxConnsPerUser: 5,
		WSMaxConns:        1000,
		WSSessionCheck:    time.Minute,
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

func TestValidateUploads(t *testing.T) {
	const limit = "MAX_UPLOAD_MB must be between 1 and 1024, got "

	tests := []struct {
		name        string
		uploadDir   string
		maxUploadMB int64
		wantErr     string // "" for no error
	}{
		{"the defaults", "./uploads", 20, ""},
		{"a full path", "/var/lib/studya/uploads", 20, ""},
		{"the smallest limit", "./uploads", 1, ""},
		{"the largest limit", "./uploads", maxUploadMBLimit, ""},
		{"no folder", "", 20, "UPLOAD_DIR must not be empty"},
		{"a folder of spaces", "   ", 20, "UPLOAD_DIR must not be empty"},
		{"a limit of 0", "./uploads", 0, limit + "0"},
		{"a negative limit", "./uploads", -5, limit + "-5"},
		{"a limit past the top", "./uploads", maxUploadMBLimit + 1, limit + "1025"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(false)
			c.UploadDir, c.MaxUploadMB = tt.uploadDir, tt.maxUploadMB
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

func TestValidateAI(t *testing.T) {
	const workers = "AI_WORKERS must be between 1 and 10, got "

	tests := []struct {
		name    string
		model   string
		workers int
		wantErr string // "" for no error
	}{
		{"the defaults", "gemini-3.1-flash-lite", 2, ""},
		{"one worker", "gemini-3.1-flash-lite", 1, ""},
		{"the most workers", "gemini-3.1-flash-lite", maxAIWorkers, ""},
		{"a model of spaces", "   ", 2, "GEMINI_MODEL must not be empty"},
		{"no workers", "gemini-3.1-flash-lite", 0, workers + "0"},
		{"negative workers", "gemini-3.1-flash-lite", -1, workers + "-1"},
		{"too many workers", "gemini-3.1-flash-lite", maxAIWorkers + 1, workers + "11"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(false)
			c.GeminiModel, c.AIWorkers = tt.model, tt.workers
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

// AI_PROVIDER is gemini, or fake in development only: the fake makes up the
// AI's answers. Anything else is refused, in any case.
func TestValidateAIProvider(t *testing.T) {
	const production = "AI_PROVIDER=fake makes up the AI's answers: it is for development, and refused when APP_ENV=production"
	tests := []struct {
		name       string
		provider   string
		production bool
		wantErr    string // "" for no error
	}{
		{"gemini", "gemini", false, ""},
		{"gemini in production", "gemini", true, ""},
		{"the fake", "fake", false, ""},
		{"the fake in production", "fake", true, production},
		{"another provider", "openai", false, `AI_PROVIDER must be gemini or fake, got "openai"`},
		{"in capitals", "FAKE", false, `AI_PROVIDER must be gemini or fake, got "FAKE"`},
		{"nothing", "", false, `AI_PROVIDER must be gemini or fake, got ""`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(tt.production)
			c.AIProvider = tt.provider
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

// In production the fake is refused first, even when other settings are
// wrong as well: its message is the one that shows.
func TestTheFakeIsRefusedFirst(t *testing.T) {
	c := validConfig(true)
	c.AIProvider = AIProviderFake
	c.BrevoAPIKey, c.GeminiAPIKey = "", ""
	c.AllowedOrigins = []string{"http://localhost:5173"} // not https: refused in production too
	if err := c.validate(); err == nil || !strings.HasPrefix(err.Error(), "AI_PROVIDER=fake makes up the AI's answers") {
		t.Errorf("validate() = %v, want the fake refused first", err)
	}
}

// The AI settings take their defaults when .env leaves them out or sets them
// to nothing, and GEMINI_API_KEY stays empty: development without a key.
func TestAISettingsDefaults(t *testing.T) {
	required := map[string]string{
		"DATABASE_URL":       "postgres://localhost:5432/study",
		"REDIS_URL":          "redis://localhost:6379/0",
		"JWT_ACCESS_SECRET":  strings.Repeat("a", minSecretLength),
		"JWT_REFRESH_SECRET": strings.Repeat("b", minSecretLength),
	}
	tests := []struct {
		name string
		vars map[string]string
	}{
		{"left out", nil},
		{"set to nothing", map[string]string{"GEMINI_API_KEY": "", "GEMINI_MODEL": "", "AI_WORKERS": "", "AI_PROVIDER": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := maps.Clone(required)
			maps.Copy(vars, tt.vars)
			// As in TestUploadSettingsDefaults: a GEMINI_API_KEY in the shell
			// that runs the test cannot change the result.
			var c Config
			if err := env.ParseWithOptions(&c, env.Options{Environment: vars}); err != nil {
				t.Fatalf("parse: %v", err)
			}
			if c.GeminiAPIKey != "" || c.GeminiModel != "gemini-3.1-flash-lite" || c.AIWorkers != 2 || c.AIProvider != AIProviderGemini {
				t.Errorf("GeminiAPIKey, GeminiModel, AIWorkers, AIProvider = %q, %q, %d, %q; want \"\", %q, 2, gemini",
					c.GeminiAPIKey, c.GeminiModel, c.AIWorkers, c.AIProvider, "gemini-3.1-flash-lite")
			}
			if err := c.validate(); err != nil {
				t.Errorf("validate() = %v, want nil: development may run without a key", err)
			}
		})
	}
}

func TestMaxUploadBytes(t *testing.T) {
	for mb, want := range map[int64]int64{1: 1_048_576, 20: 20_971_520, 1024: 1_073_741_824} {
		c := &Config{MaxUploadMB: mb}
		if got := c.MaxUploadBytes(); got != want {
			t.Errorf("MaxUploadBytes() with MaxUploadMB %d = %d, want %d", mb, got, want)
		}
	}
}

// The upload settings take their defaults when .env leaves them out, and also
// when it sets them to nothing (UPLOAD_DIR=): the env library does that. So
// validateUploads only sees an empty folder when it is made of spaces.
func TestUploadSettingsDefaults(t *testing.T) {
	required := map[string]string{
		"DATABASE_URL":       "postgres://localhost:5432/study",
		"REDIS_URL":          "redis://localhost:6379/0",
		"JWT_ACCESS_SECRET":  strings.Repeat("a", minSecretLength),
		"JWT_REFRESH_SECRET": strings.Repeat("b", minSecretLength),
	}
	tests := []struct {
		name string
		vars map[string]string
	}{
		{"left out", nil},
		{"set to nothing", map[string]string{"UPLOAD_DIR": "", "MAX_UPLOAD_MB": ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := maps.Clone(required)
			maps.Copy(vars, tt.vars)
			// Environment replaces the real environment, so the variables of the
			// shell that runs the test cannot change the result.
			var c Config
			if err := env.ParseWithOptions(&c, env.Options{Environment: vars}); err != nil {
				t.Fatalf("parse: %v", err)
			}
			if c.UploadDir != "./uploads" || c.MaxUploadMB != 20 {
				t.Errorf("UploadDir, MaxUploadMB = %q, %d; want %q, 20", c.UploadDir, c.MaxUploadMB, "./uploads")
			}
		})
	}
}

// The WebSocket limits: each between 1 and its top, and the session check
// between a second and an hour.
func TestValidateWS(t *testing.T) {
	tests := []struct {
		name         string
		perUser      int
		total        int
		sessionCheck time.Duration
		wantErr      string // "" for no error
	}{
		{"the defaults", 5, 1000, time.Minute, ""},
		{"the smallest", 1, 1, time.Second, ""},
		{"the largest", 100, 100000, time.Hour, ""},
		{"no socket per user", 0, 1000, time.Minute, "WS_MAX_CONNS_PER_USER must be between 1 and 100, got 0"},
		{"too many per user", 101, 1000, time.Minute, "WS_MAX_CONNS_PER_USER must be between 1 and 100, got 101"},
		{"no socket in all", 5, 0, time.Minute, "WS_MAX_CONNS must be between 1 and 100000, got 0"},
		{"too many in all", 5, 100001, time.Minute, "WS_MAX_CONNS must be between 1 and 100000, got 100001"},
		{"a check too often", 5, 1000, 999 * time.Millisecond, "WS_SESSION_CHECK must be between 1s and 1h, got 999ms"},
		{"a check too rare", 5, 1000, time.Hour + time.Second, "WS_SESSION_CHECK must be between 1s and 1h, got 1h0m1s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := validConfig(false)
			c.WSMaxConnsPerUser, c.WSMaxConns, c.WSSessionCheck = tt.perUser, tt.total, tt.sessionCheck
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

// The WebSocket settings take their defaults when .env leaves them out or
// sets them to nothing, and read what it sets.
func TestWSSettingsDefaults(t *testing.T) {
	required := map[string]string{
		"DATABASE_URL":       "postgres://localhost:5432/study",
		"REDIS_URL":          "redis://localhost:6379/0",
		"JWT_ACCESS_SECRET":  strings.Repeat("a", minSecretLength),
		"JWT_REFRESH_SECRET": strings.Repeat("b", minSecretLength),
	}
	tests := []struct {
		name           string
		vars           map[string]string
		perUser, total int
		sessionCheck   time.Duration
	}{
		{"left out", nil, 5, 1000, time.Minute},
		{"set to nothing", map[string]string{"WS_MAX_CONNS_PER_USER": "", "WS_MAX_CONNS": "", "WS_SESSION_CHECK": ""}, 5, 1000, time.Minute},
		{"set", map[string]string{"WS_MAX_CONNS_PER_USER": "3", "WS_MAX_CONNS": "50", "WS_SESSION_CHECK": "30s"}, 3, 50, 30 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := maps.Clone(required)
			maps.Copy(vars, tt.vars)
			var c Config
			if err := env.ParseWithOptions(&c, env.Options{Environment: vars}); err != nil {
				t.Fatalf("parse: %v", err)
			}
			if c.WSMaxConnsPerUser != tt.perUser || c.WSMaxConns != tt.total || c.WSSessionCheck != tt.sessionCheck {
				t.Errorf("got %d, %d, %v; want %d, %d, %v", c.WSMaxConnsPerUser, c.WSMaxConns, c.WSSessionCheck, tt.perUser, tt.total, tt.sessionCheck)
			}
			if err := c.validate(); err != nil {
				t.Errorf("validate() = %v, want nil", err)
			}
		})
	}
}

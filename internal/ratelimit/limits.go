package ratelimit

import (
	"time"

	"github.com/go-redis/redis_rate/v10"
)

// Rule is one rate limit: its name, which is part of the Redis key, how many
// requests it allows, and what it counts them by.
type Rule struct {
	Name  string
	Limit redis_rate.Limit
	Key   KeyFunc
}

// Every rate limit, in one place. No two may share a name, or they share their
// counts. Later days add the other AI limits here too (flashcard generation,
// chat).
var (
	Global         = Rule{"global", redis_rate.PerMinute(100), ByIP} // every route but GET /health
	Login          = Rule{"login", redis_rate.PerMinute(5), ByIP}    // POST /auth/login
	Register       = Rule{"register", redis_rate.PerHour(10), ByIP}  // POST /auth/register
	Google         = Rule{"google", redis_rate.PerMinute(10), ByIP}  // POST /auth/google
	Refresh        = Rule{"refresh", redis_rate.PerMinute(30), ByIP} // POST /auth/refresh
	ForgotPassword = Rule{"forgot-password", per15Minutes(3), ByIP}  // POST /auth/forgot-password
	ResetPassword  = Rule{"reset-password", per15Minutes(10), ByIP}  // POST /auth/reset-password
	User           = Rule{"user", redis_rate.PerMinute(300), ByUser} // every route behind RequireAuth
	// POST /workspaces/:id/invites, after User. Its answer tells whether an
	// email has an account, so a low limit stops anyone checking many emails.
	Invite = Rule{"invite", redis_rate.PerHour(20), ByUser}
	// POST /resources/upload, after User. Each upload writes up to
	// MAX_UPLOAD_MB to the server's disk.
	Upload = Rule{"upload", redis_rate.PerHour(30), ByUser}
	// POST /questions, after User. It is no middleware: the question service
	// counts it itself (Builder.ForUser), once the request has passed its own
	// checks, so a 404, a 400 or a 409 uses none up. Each counted request
	// asks Gemini, whose free tier allows only a few.
	AIGenerate = Rule{"ai-generate", redis_rate.PerHour(10), ByUser}
)

// per15Minutes allows rate requests per 15 minutes, all at once if they come
// together, the way redis_rate.PerMinute does per minute.
func per15Minutes(rate int) redis_rate.Limit {
	return redis_rate.Limit{Rate: rate, Burst: rate, Period: 15 * time.Minute}
}

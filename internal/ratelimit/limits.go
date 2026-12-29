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
// counts.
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
	// POST /questions and POST /flashcards/sets, after User. It is no
	// middleware: the question and flashcard services count it themselves
	// (Builder.ForUser), once the request has passed its own checks, so a
	// 404, a 400 or a 409 uses none up. Both count this one rule, so a user
	// has 10 AI generations an hour, of questions and flashcards together:
	// each counted request asks Gemini, whose free tier allows only a few.
	AIGenerate = Rule{"ai-generate", redis_rate.PerHour(10), ByUser}
	// POST /questions/:id/regenerate, after User. Counted like AIGenerate, by
	// the question service. One question costs less than a generation, but
	// the AI still reads every linked file for it.
	AIRegenerate = Rule{"ai-regenerate", redis_rate.PerHour(30), ByUser}
	// GET /questions/export/pdf, after User. Counted like AIGenerate, by the
	// question service, once it has found questions to export. Each export
	// makes a PDF in the server's memory.
	Export = Rule{"export", redis_rate.PerHour(30), ByUser}
	// POST /quizzes/:id/attempts, after User. Counted like AIGenerate, by the
	// quiz service, once it has found the quiz: a 404 uses none up. Each
	// attempt saves a row for every question of the quiz.
	QuizAttempt = Rule{"quiz-attempt", redis_rate.PerHour(60), ByUser}
	// POST /chat/ws-ticket, after User. Each ticket is a key in Redis for
	// 30 seconds.
	WSTicket = Rule{"ws-ticket", redis_rate.PerMinute(30), ByUser}
	// The chat's questions to the AI, chat:sendMessage and chat:editMessage
	// on the WebSocket. Counted like AIGenerate, by the chat's tutor, once a
	// message has passed its checks and taken the chat's lock, so a refused
	// message uses none up. Its own budget, apart from AIGenerate: one chat
	// message asks the AI far less than a generation does.
	AIChat = Rule{"ai-chat", redis_rate.PerHour(30), ByUser}
	// GET /chat, the WebSocket's handshake, after Global. The upgrade comes
	// before the ticket is checked, so this limit, by IP, is what stops a
	// client from opening sockets without one.
	WSConnect = Rule{"ws-connect", redis_rate.PerMinute(30), ByIP}
	// POST /contact, the public contact form, after Global. Each message
	// is saved and emailed to the team's inbox, so a low limit stops anyone
	// filling both. A message that the honeypot drops counts too, so a bot
	// sees no difference.
	Contact = Rule{"contact", redis_rate.PerHour(3), ByIP}
)

// per15Minutes allows rate requests per 15 minutes, all at once if they come
// together, the way redis_rate.PerMinute does per minute.
func per15Minutes(rate int) redis_rate.Limit {
	return redis_rate.Limit{Rate: rate, Burst: rate, Period: 15 * time.Minute}
}

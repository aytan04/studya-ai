package ws

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"github.com/aytan04/studya/internal/auth"
	"github.com/aytan04/studya/internal/observability"
	"github.com/aytan04/studya/internal/response"
)

// Authenticator checks an access token: *auth.Authenticator is one. Its
// errors are *response.AppError: 401 for a token that does not pass, 503
// when the blocklist cannot be asked.
type Authenticator interface {
	Authenticate(ctx context.Context, rawToken string) (auth.Principal, error)
}

// Deps are what the socket's routes need.
type Deps struct {
	Tickets TicketStore
	Auth    Authenticator
	// Blocklist holds the revoked tokens: for the ticket at the handshake,
	// and for the session checks of an open socket.
	Blocklist auth.Blocklist
	Hub       *Hub
	// Handlers are the events besides system:ping, which this package
	// serves itself.
	Handlers Handlers
	// Origins are the browser origins that may open a socket:
	// config.AllowedOrigins.
	Origins []string
	Options Options
	Logger  *slog.Logger
}

// Handler serves the socket's two routes.
type Handler struct {
	d        Deps
	handlers Handlers
	accept   websocket.AcceptOptions
	now      func() time.Time
}

func NewHandler(d Deps) *Handler {
	handlers := Handlers{EventPing: pong}
	maps.Copy(handlers, d.Handlers)
	d.Options = d.Options.withDefaults()
	return &Handler{
		d:        d,
		handlers: handlers,
		accept:   websocket.AcceptOptions{OriginPatterns: originPatterns(d.Origins)},
		now:      time.Now,
	}
}

// originPatterns are the origins as coder/websocket wants them in
// OriginPatterns. A pattern that holds "://" is matched against the
// Origin's scheme and host, so "https://app.example.com" lets only that
// page in, not http://app.example.com. A pattern is a path.Match pattern,
// and an origin is an exact name: so the characters that path.Match gives a
// meaning to are escaped ("[" is in an IPv6 host). coder/websocket always
// lets in a page of the API's own host.
func originPatterns(origins []string) []string {
	escape := strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)
	list := make([]string, 0, len(origins))
	for _, o := range origins {
		list = append(list, escape.Replace(o))
	}
	return list
}

// TicketResponse is the answer of POST /chat/ws-ticket. ExpiresIn is how
// many seconds the ticket waits to be used.
type TicketResponse struct {
	Ticket    string `json:"ticket"`
	ExpiresIn int    `json:"expiresIn"`
}

// Ticket handles POST /chat/ws-ticket.
//
//	@Summary		Get a ticket to open the WebSocket
//	@Description	A one-time ticket for ws(s)://host/chat?ticket=…: a browser cannot send the access token in a header on a WebSocket, and a token in the URL would end up in proxy logs. The ticket opens one socket, within 30 seconds; it is signed in as the access token's user until that token expires or is revoked (logout). 30 tickets a minute per user.
//	@Tags			chat
//	@Produce		json
//	@Security		BearerAuth
//	@Success		201	{object}	response.Envelope{data=TicketResponse}
//	@Failure		401	{object}	response.Failure	"Missing, invalid, expired or revoked access token"
//	@Failure		429	{object}	response.Failure	"Too many requests, or more than 30 tickets in a minute"
//	@Failure		500	{object}	response.Failure
//	@Failure		503	{object}	response.Failure	"Redis is down: no ticket can be stored, nor the token checked"
//	@Router			/api/v1/chat/ws-ticket [post]
func (h *Handler) Ticket(c *gin.Context) {
	ticket, err := h.d.Tickets.Issue(c.Request.Context(), auth.MustCurrentUser(c))
	if err != nil {
		response.Error(c, &response.AppError{Status: http.StatusServiceUnavailable, Message: "Service temporarily unavailable", Err: err})
		return
	}
	response.Created(c, TicketResponse{Ticket: ticket, ExpiresIn: int(TicketTTL / time.Second)})
}

// Connect handles GET /chat, the WebSocket. Swagger cannot describe a
// WebSocket: README.md does.
//
// Before the upgrade, only the Origin is checked (coder/websocket answers
// 403, after the CORS middleware's own 403), and the "ws-connect" limit by
// IP (429, its middleware). Who the caller is, it checks after the
// upgrade: a browser cannot read the HTTP status of a handshake that
// fails, only "connection failed", but it can read a close code.
func (h *Handler) Connect(c *gin.Context) {
	conn, err := websocket.Accept(c.Writer, c.Request, &h.accept)
	if err != nil {
		_ = c.Error(err) // for the request log: Accept has answered (403, 426)
		return
	}
	// The socket keeps the request's values, such as the request id, but
	// not its end: a deadline that a middleware may one day give requests
	// must not cut a socket. (The request's context itself stays valid
	// until this handler returns, hijacked or not: see http.Hijacker.)
	ctx := context.WithoutCancel(c.Request.Context())
	rid := response.RequestIDFrom(ctx)
	p, code, reason := h.authenticate(ctx, c.Request)
	if code != 0 {
		h.d.Logger.InfoContext(ctx, "websocket refused", "code", int(code), "reason", reason, "request_id", rid)
		_ = conn.Close(code, reason)
		return
	}
	// Sentry names the user of the socket's errors, by id only.
	observability.SetUser(ctx, p.UserID)
	client := h.newClient(ctx, conn, p)
	if err := h.d.Hub.Register(client); err != nil {
		code, reason := CodeTooManySockets, reasonTooManySockets
		if errors.Is(err, ErrClosing) {
			code, reason = websocket.StatusGoingAway, ReasonRestarting
		}
		h.d.Logger.InfoContext(ctx, "websocket refused", "user_id", p.UserID, "code", int(code), "reason", reason, "request_id", rid)
		client.stop(code, reason)
		_ = conn.Close(code, reason)
		return
	}
	start := h.now()
	h.d.Logger.InfoContext(ctx, "websocket connected", "user_id", p.UserID, "request_id", rid)
	client.Send(Event{Event: EventReady, Data: readyData{UserID: p.UserID, ServerTime: start.UTC()}})
	code, reason = client.run()
	h.d.Logger.InfoContext(ctx, "websocket closed", "user_id", p.UserID, "code", int(code), "reason", reason,
		"duration", h.now().Sub(start).Round(time.Millisecond), "request_id", rid)
}

// authenticate finds who opens the socket: from the ticket in ?ticket=, or
// else from the access token in the Authorization header. A refusal comes
// back as the close code and reason to send: 4401 for credentials that are
// missing, wrong, used or expired; 1011 when Redis cannot tell.
func (h *Handler) authenticate(ctx context.Context, r *http.Request) (auth.Principal, websocket.StatusCode, string) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if ticket := r.URL.Query().Get("ticket"); ticket != "" {
		return h.redeem(ctx, ticket)
	}
	token, ok := auth.BearerToken(r.Header.Get("Authorization"))
	if !ok {
		return auth.Principal{}, CodeUnauthorized, reasonUnauthorized
	}
	p, err := h.d.Auth.Authenticate(ctx, token)
	if err != nil {
		if response.FromError(err).Status == http.StatusUnauthorized {
			return auth.Principal{}, CodeUnauthorized, reasonUnauthorized
		}
		// The blocklist cannot be asked: Authenticate has logged it.
		return auth.Principal{}, websocket.StatusInternalError, reasonTryAgainLater
	}
	return p, 0, ""
}

// redeem spends the ticket. A ticket outlives neither its access token nor
// a logout of that token since it was made: both are checked too.
func (h *Handler) redeem(ctx context.Context, ticket string) (auth.Principal, websocket.StatusCode, string) {
	p, err := h.d.Tickets.Redeem(ctx, ticket)
	switch {
	case errors.Is(err, ErrInvalidTicket):
		return auth.Principal{}, CodeUnauthorized, reasonUnauthorized
	case err != nil:
		h.d.Logger.ErrorContext(ctx, "websocket tickets unavailable", "request_id", response.RequestIDFrom(ctx), "error", err)
		return auth.Principal{}, websocket.StatusInternalError, reasonTryAgainLater
	}
	if !p.ExpiresAt.After(h.now()) {
		return auth.Principal{}, CodeUnauthorized, reasonUnauthorized
	}
	revoked, err := h.d.Blocklist.IsRevoked(ctx, p.JTI)
	switch {
	case err != nil:
		h.d.Logger.ErrorContext(ctx, "token blocklist unavailable",
			"user_id", p.UserID, "request_id", response.RequestIDFrom(ctx), "error", err)
		return auth.Principal{}, websocket.StatusInternalError, reasonTryAgainLater
	case revoked:
		return auth.Principal{}, CodeUnauthorized, reasonUnauthorized
	}
	return p, 0, ""
}

// newClient is the socket of p on conn, not yet running.
func (h *Handler) newClient(ctx context.Context, conn *websocket.Conn, p auth.Principal) *Client {
	ctx, cancel := context.WithCancel(ctx)
	return &Client{
		UserID:    p.UserID,
		conn:      conn,
		hub:       h.d.Hub,
		principal: p,
		handlers:  h.handlers,
		blocklist: h.d.Blocklist,
		opts:      h.d.Options,
		logger:    h.d.Logger,
		now:       h.now,
		send:      make(chan []byte, sendBuffer),
		ctx:       ctx,
		cancel:    cancel,
		done:      make(chan struct{}),
	}
}

package auth

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the auth endpoints. A handler never sends
// a db.User: it holds the password and refresh token hashes.

// RegisterRequest is the body of POST /auth/register. The password's max=128
// keeps anyone from sending a huge password for the server to hash.
type RegisterRequest struct {
	Email    string `json:"email" binding:"required,email,max=254"`
	Password string `json:"password" binding:"required,min=8,max=128"`
	Name     string `json:"name" binding:"required,min=1,max=100"`
}

// LoginRequest is the body of POST /auth/login.
type LoginRequest struct {
	Email    string `json:"email" binding:"required,email"`
	Password string `json:"password" binding:"required,max=128"`
}

// GoogleLoginRequest is the body of POST /auth/google: the OAuth access token
// the frontend got from Google for this app. Not an ID token, the "credential"
// the Sign In With Google button gives: that gets 401 Invalid Google token.
type GoogleLoginRequest struct {
	AccessToken string `json:"accessToken" binding:"required,max=4096"`
}

// ForgotPasswordRequest is the body of POST /auth/forgot-password.
type ForgotPasswordRequest struct {
	Email string `json:"email" binding:"required,email,max=254"`
}

// ResetPasswordRequest is the body of POST /auth/reset-password: the token from
// the emailed link, and the new password, with register's limits.
type ResetPasswordRequest struct {
	Token       string `json:"token" binding:"required,max=200"`
	NewPassword string `json:"newPassword" binding:"required,min=8,max=128"`
}

// RefreshRequest is the optional body of POST /auth/refresh and /auth/logout,
// for a client that keeps no cookies. The refresh_token cookie wins when the
// request has one.
type RefreshRequest struct {
	RefreshToken string `json:"refreshToken"`
}

type UserResponse struct {
	ID          int64     `json:"id"`
	Email       string    `json:"email"`
	Name        string    `json:"name"`
	HasPassword bool      `json:"hasPassword"` // false for accounts that sign in with Google only
	CreatedAt   time.Time `json:"createdAt"`
}

// toUserResponse sends times in UTC, like the timestamp in error bodies.
func toUserResponse(u db.User) UserResponse {
	return UserResponse{
		ID:          u.ID,
		Email:       u.Email,
		Name:        u.Name,
		HasPassword: u.PasswordHash != nil,
		CreatedAt:   u.CreatedAt.UTC(),
	}
}

// AuthResponse is the body of register, login and refresh. Its tokens hold the
// refresh token as well as the access token; the cookie carries it too (see
// TokenPair).
type AuthResponse struct {
	User   UserResponse `json:"user"`
	Tokens TokenPair    `json:"tokens"`
}

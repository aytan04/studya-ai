// Package settings serves the signed-in user's own settings: for now, their
// profile.
package settings

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/user"
)

// Repository is what the service needs from the users table, so tests can pass
// a fake. A missing user comes back as user.ErrNotFound.
type Repository interface {
	GetByID(ctx context.Context, id int64) (db.User, error)
	UpdateName(ctx context.Context, id int64, name string) (db.User, error)
}

type Service struct {
	repo Repository
}

func NewService(repo Repository) *Service {
	return &Service{repo: repo}
}

// Profile returns the user's profile. A user who is gone (the account was
// deleted, the access token is still valid) gets 404.
func (s *Service) Profile(ctx context.Context, userID int64) (user.Response, error) {
	u, err := s.repo.GetByID(ctx, userID)
	if errors.Is(err, user.ErrNotFound) {
		return user.Response{}, response.NotFound("User not found")
	}
	if err != nil {
		return user.Response{}, fmt.Errorf("get user %d: %w", userID, err)
	}
	return user.ToResponse(u), nil
}

// UpdateProfile changes the fields req sends, and returns the updated profile.
func (s *Service) UpdateProfile(ctx context.Context, userID int64, req UpdateProfileRequest) (user.Response, error) {
	if req.Name == nil {
		return user.Response{}, response.BadRequest("Nothing to update")
	}
	name := strings.TrimSpace(*req.Name)
	if name == "" {
		return user.Response{}, response.BadRequest("Name cannot be empty")
	}
	u, err := s.repo.UpdateName(ctx, userID, name)
	if errors.Is(err, user.ErrNotFound) {
		return user.Response{}, response.NotFound("User not found")
	}
	if err != nil {
		return user.Response{}, fmt.Errorf("update name of user %d: %w", userID, err)
	}
	return user.ToResponse(u), nil
}

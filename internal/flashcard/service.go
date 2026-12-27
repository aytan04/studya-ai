// Package flashcard serves the flashcard sets of a workspace: the AI makes a
// set from files (POST /flashcards/sets), and the workspace's members study
// it. The owner and editors rename a set, edit, move, add and delete its
// cards, and delete it.
//
// POST and GET /flashcards/sets name the workspace, and check access with
// Access.Require. The routes with /:id name a set or a card by its own id,
// and use the child-row pattern (see workspace.CheckRole): one query finds
// the row and the caller's role together, so a row that does not exist and
// one in another workspace get the same 404.
package flashcard

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aierr"
	"github.com/aytan04/studya/internal/aigen"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/response"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// Repository is what the service needs from the database, so tests can pass
// a fake. Each method says which sentinel error it gives (see
// repository.go); a membership it cannot find is workspace.ErrNotMember.
type Repository interface {
	workspace.MembershipReader
	// GetWorkbenchForUser finds the workbench with the user's role in its
	// workspace; workbench.ErrNotFound when there is none, or the user is not
	// in its workspace.
	GetWorkbenchForUser(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error)
	// ListWorkbenchFiles returns the files linked to the workbench, for the AI.
	ListWorkbenchFiles(ctx context.Context, workbenchID int64) ([]resource.Resource, error)
	// ListResourceFiles returns those of the resources with these ids that
	// are the workspace's, for the AI.
	ListResourceFiles(ctx context.Context, workspaceID int64, ids []int64) ([]resource.Resource, error)
	// CreateSet makes the set with its cards, in their order, in one
	// transaction; workspace.ErrNotFound when the user may no longer edit
	// the workspace.
	CreateSet(ctx context.Context, workspaceID, userID int64, title, description string, cards []Card) (db.FlashcardSet, []db.Flashcard, error)
	// ListSets returns the workspace's sets, the most recently changed first.
	ListSets(ctx context.Context, workspaceID int64) ([]db.ListFlashcardSetsRow, error)
	GetSetForUser(ctx context.Context, id, userID int64) (db.GetFlashcardSetForUserRow, error)
	// Cards returns the set's cards in their order.
	Cards(ctx context.Context, setID int64) ([]db.Flashcard, error)
	UpdateSet(ctx context.Context, id, userID int64, title, description string) (db.ListFlashcardSetsRow, error)
	DeleteSet(ctx context.Context, id, userID int64) error
	GetCardForUser(ctx context.Context, id, userID int64) (db.GetFlashcardForUserRow, error)
	// UpdateCard writes c over the card, and moves it when position is not
	// nil; ErrDuplicateFront when another card of the set has its front.
	UpdateCard(ctx context.Context, setID, cardID, userID int64, c Card, position *int) (db.Flashcard, error)
	DeleteCard(ctx context.Context, setID, cardID, userID int64) error
	// AddCard puts c at the end of the set; ErrSetFull, ErrDuplicateFront.
	AddCard(ctx context.Context, setID, userID int64, c Card) (db.Flashcard, error)
}

// Limits are the rate limits that the service counts itself, once a request
// has passed its own checks (see ratelimit.Builder.ForUser). A nil one
// counts nothing.
type Limits struct {
	// Generate counts "ai-generate": POST /questions counts the same limit,
	// so that a user's AI generations of every kind share one budget.
	Generate func(ctx context.Context, userID int64) error
}

// Service serves flashcard sets. Every method checks access first.
type Service struct {
	repo   Repository
	access *workspace.Access
	files  aigen.GeminiFiles
	gen    ai.Generator
	locks  aigen.Locker
	limits Limits
	logger *slog.Logger
	// now is the clock, for the date in a set's title: tests change it.
	now func() time.Time
}

// NewService returns the service. files makes the Gemini copies:
// resource.Service. gen is the AI model that every feature shares (see
// ai.WithConcurrencyLimit); with a nil gen, Generate answers 503.
func NewService(repo Repository, files aigen.GeminiFiles, gen ai.Generator, locks aigen.Locker, limits Limits, logger *slog.Logger) *Service {
	if gen == nil {
		gen = aigen.NoModel{}
	}
	if limits.Generate == nil {
		limits.Generate = func(context.Context, int64) error { return nil }
	}
	return &Service{repo: repo, access: workspace.NewAccess(repo), files: files, gen: gen, locks: locks,
		limits: limits, logger: logger, now: time.Now}
}

// The 400s for the files that the AI cannot read, by where they come from
// (see aigen.UsableFiles). A list of resources has 1 to 10 ids (the
// binding), each one of the workspace: so its None and TooMany never come.
var (
	linkedFiles = aigen.FileMessages{
		None:       "Link at least one resource to this workbench first",
		Unreadable: "None of the linked files could be read",
		TooMany:    fmt.Sprintf("Flashcard generation uses at most %d files. Unlink some files first.", aigen.MaxFiles),
	}
	chosenFiles = aigen.FileMessages{
		None:       "Send either workbenchId or resourceIds",
		Unreadable: "None of these files could be read",
		TooMany:    fmt.Sprintf("Flashcard generation uses at most %d files", aigen.MaxFiles),
	}
)

// Generate asks the AI for a set of cards from the files of a workbench, or
// from some resources, of the workspace, saves it, and returns it with its
// cards in the order the AI wrote them. The owner and editors may.
//
// The cheap checks come first, so a request that cannot work spends none of
// the free tier's few AI calls, and none of the user's generations:
//
//  1. Access.Require: 404 "Workspace not found", or 403.
//  2. Exactly one of workbenchId and resourceIds (400), and the language
//     (400).
//  3. The files (sources): a workbench of another workspace is 404
//     "Workbench not found", as one that does not exist; a resource of
//     another workspace is a 400. Then aigen.UsableFiles: some still
//     processing (409), none that can be read (400), more than 10 (400).
//  4. The lock of the user's generation in the workspace: another one runs
//     (409). It stops a double click from asking the AI twice.
//  5. The user's "ai-generate" rate limit (429), which question generation
//     counts too. It comes after the lock, so a double click uses up one
//     generation, not two.
//  6. A fresh Gemini copy of each file (aigen.Copies), and the AI's answer,
//     with at most one retry (write), together in generateBudget.
//  7. The save, in one transaction, with a context of its own.
//
// Every error of the AI has its answer (aierr.Map); then nothing is saved.
// Created may be lower than requested: the AI gave too few good cards,
// which is no error.
func (s *Service) Generate(ctx context.Context, userID int64, req GenerateRequest) (GenerateResponse, error) {
	if _, err := s.access.Require(ctx, userID, req.WorkspaceID, workspace.PermEdit); err != nil {
		return GenerateResponse{}, err
	}
	if (req.WorkbenchID == 0) == (len(req.ResourceIDs) == 0) {
		return GenerateResponse{}, response.BadRequest("Send either workbenchId or resourceIds")
	}
	p, err := newPlan(req)
	if err != nil {
		return GenerateResponse{}, err
	}
	files, msgs, err := s.sources(ctx, userID, req)
	if err != nil {
		return GenerateResponse{}, err
	}

	unlock, ok, err := s.locks.Lock(ctx, generationLockKey(req.WorkspaceID, userID), generationLockTTL)
	if err != nil {
		return GenerateResponse{}, aigen.LockUnavailable(fmt.Errorf("lock the flashcards of user %d in workspace %d: %w", userID, req.WorkspaceID, err))
	}
	if !ok {
		return GenerateResponse{}, response.Conflict("A flashcard set is already being generated")
	}
	defer unlock()

	if err := s.limits.Generate(ctx, userID); err != nil {
		return GenerateResponse{}, err
	}

	start := time.Now()
	aiCtx, cancel := context.WithTimeout(ctx, generateBudget)
	defer cancel()
	refs, err := aigen.Copies(aiCtx, s.files, files, s.logger)
	if err != nil {
		return GenerateResponse{}, aierr.Map(ctx, s.logger, err)
	}
	if len(refs) == 0 {
		return GenerateResponse{}, response.BadRequest(msgs.Unreadable)
	}
	o, err := s.write(aiCtx, p, refs)
	if err != nil {
		s.logGeneration(ctx, req.WorkspaceID, len(refs), p, o, 0, start, err)
		return GenerateResponse{}, aierr.Map(ctx, s.logger, err)
	}

	// The AI has answered, and its quota is spent: the save has a context of
	// its own, so a client that has gone away finds the set later.
	saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer cancelSave()
	set, cards, err := s.repo.CreateSet(saveCtx, req.WorkspaceID, userID,
		setTitle(req.Title, o.title, s.now()), setDescription(o.description), o.round.Items)
	if err != nil {
		s.logGeneration(ctx, req.WorkspaceID, len(refs), p, o, 0, start, err)
		if errors.Is(err, workspace.ErrNotFound) {
			return GenerateResponse{}, response.NotFound("Workspace not found")
		}
		return GenerateResponse{}, fmt.Errorf("save a flashcard set in workspace %d: %w", req.WorkspaceID, err)
	}
	s.logGeneration(ctx, req.WorkspaceID, len(refs), p, o, len(cards), start, nil)
	return GenerateResponse{Requested: p.count, Created: len(cards), Set: detailOf(set, cards)}, nil
}

// sources returns the files of the request that the AI may read (see
// aigen.UsableFiles), and the messages for them. The workspace is checked
// already: a workbench must be one of its workbenches, and each resource one
// of its resources. A resource id that comes twice counts once.
func (s *Service) sources(ctx context.Context, userID int64, req GenerateRequest) ([]resource.Resource, aigen.FileMessages, error) {
	if req.WorkbenchID != 0 {
		w, err := s.repo.GetWorkbenchForUser(ctx, req.WorkbenchID, userID)
		if errors.Is(err, workbench.ErrNotFound) || (err == nil && w.WorkspaceID != req.WorkspaceID) {
			// The same answer for a workbench that does not exist and one of
			// another workspace: the client must not learn which ids exist.
			return nil, linkedFiles, response.NotFound("Workbench not found")
		}
		if err != nil {
			return nil, linkedFiles, fmt.Errorf("get workbench %d for user %d: %w", req.WorkbenchID, userID, err)
		}
		files, err := s.repo.ListWorkbenchFiles(ctx, w.ID)
		if err != nil {
			return nil, linkedFiles, fmt.Errorf("list the files of workbench %d: %w", w.ID, err)
		}
		usable, err := aigen.UsableFiles(files, linkedFiles)
		return usable, linkedFiles, err
	}

	ids := uniqueIDs(req.ResourceIDs)
	files, err := s.repo.ListResourceFiles(ctx, req.WorkspaceID, ids)
	if err != nil {
		return nil, chosenFiles, fmt.Errorf("list resources %v of workspace %d: %w", ids, req.WorkspaceID, err)
	}
	if len(files) != len(ids) {
		// The same answer for an id that does not exist and one of another
		// workspace, as for the links of a workbench.
		return nil, chosenFiles, response.BadRequest("Some resources do not exist in this workspace")
	}
	usable, err := aigen.UsableFiles(files, chosenFiles)
	return usable, chosenFiles, err
}

// List returns the sets of the workspace, the most recently changed first,
// each with how many cards it has. Any member may see them. With none, the
// list is empty, not nil, so it goes out as [].
func (s *Service) List(ctx context.Context, userID, workspaceID int64) ([]SetResponse, error) {
	if _, err := s.access.Require(ctx, userID, workspaceID, workspace.PermView); err != nil {
		return nil, err
	}
	rows, err := s.repo.ListSets(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list the flashcard sets of workspace %d: %w", workspaceID, err)
	}
	return setsOf(rows), nil
}

// Get returns the set with its cards in their order: by position, then id.
// Any member may see it.
func (s *Service) Get(ctx context.Context, userID, id int64) (SetDetail, error) {
	row, err := s.setFor(ctx, userID, id, workspace.PermView)
	if err != nil {
		return SetDetail{}, err
	}
	cards, err := s.repo.Cards(ctx, id)
	if err != nil {
		return SetDetail{}, fmt.Errorf("list the cards of set %d: %w", id, err)
	}
	set := db.FlashcardSet{ID: row.ID, WorkspaceID: row.WorkspaceID, Title: row.Title, Description: row.Description,
		CreatedByID: row.CreatedByID, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt}
	return detailOf(set, cards), nil
}

// UpdateSet changes the title or the description of the set, or both, and
// returns the set. The owner and editors may. A request with no field is a
// 400 "Nothing to update", and so is a title of spaces only; both come after
// the access check, so an outsider still gets the 404.
func (s *Service) UpdateSet(ctx context.Context, userID, id int64, req UpdateSetRequest) (SetResponse, error) {
	row, err := s.setFor(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return SetResponse{}, err
	}
	if req.empty() {
		return SetResponse{}, response.BadRequest("Nothing to update")
	}
	title, description := row.Title, row.Description
	if req.Title != nil {
		title = strings.TrimSpace(*req.Title)
		if title == "" {
			return SetResponse{}, response.BadRequest("Title cannot be empty")
		}
	}
	if req.Description != nil {
		description = strings.TrimSpace(*req.Description)
	}
	updated, err := s.repo.UpdateSet(ctx, id, userID, title, description)
	if err != nil {
		return SetResponse{}, setNotFound(fmt.Errorf("update set %d: %w", id, err))
	}
	return setOf(updated), nil
}

// DeleteSet deletes the set, and with it its cards (ON DELETE CASCADE). The
// owner and editors may.
func (s *Service) DeleteSet(ctx context.Context, userID, id int64) error {
	if _, err := s.setFor(ctx, userID, id, workspace.PermEdit); err != nil {
		return err
	}
	if err := s.repo.DeleteSet(ctx, id, userID); err != nil {
		return setNotFound(fmt.Errorf("delete set %d: %w", id, err))
	}
	return nil
}

// UpdateCard changes the fields of the card that req holds, and returns the
// card. The owner and editors may. The card that results goes through
// NormalizeCard, the rules for the AI's cards too: when it breaks one,
// nothing changes, and the answer is a 400 that says which. Its front may
// not be another card's front (409). A position moves the card there (see
// Repository.UpdateCard). A request with no field is a 400 "Nothing to
// update", after the access check.
func (s *Service) UpdateCard(ctx context.Context, userID, id int64, req UpdateCardRequest) (CardResponse, error) {
	row, err := s.cardFor(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return CardResponse{}, err
	}
	if req.empty() {
		return CardResponse{}, response.BadRequest("Nothing to update")
	}
	c := Card{Front: row.Front, Back: row.Back}
	if req.Front != nil {
		c.Front = *req.Front
	}
	if req.Back != nil {
		c.Back = *req.Back
	}
	c, err = NormalizeCard(c)
	if err != nil {
		return CardResponse{}, badCard(err)
	}
	updated, err := s.repo.UpdateCard(ctx, row.SetID, id, userID, c, req.Position)
	if err != nil {
		return CardResponse{}, cardError(fmt.Errorf("update card %d: %w", id, err))
	}
	return cardOf(updated), nil
}

// DeleteCard deletes the card. The owner and editors may. The others keep
// their places.
func (s *Service) DeleteCard(ctx context.Context, userID, id int64) error {
	row, err := s.cardFor(ctx, userID, id, workspace.PermEdit)
	if err != nil {
		return err
	}
	if err := s.repo.DeleteCard(ctx, row.SetID, id, userID); err != nil {
		return cardError(fmt.Errorf("delete card %d: %w", id, err))
	}
	return nil
}

// AddCard puts a card that the user wrote at the end of the set, and returns
// it. The owner and editors may. The card goes through NormalizeCard (400),
// its front may not be another card's front (409), and a set holds at most
// maxCards cards (409).
func (s *Service) AddCard(ctx context.Context, userID, setID int64, req AddCardRequest) (CardResponse, error) {
	if _, err := s.setFor(ctx, userID, setID, workspace.PermEdit); err != nil {
		return CardResponse{}, err
	}
	// The request holds the fields of a Card, and nothing else: the
	// conversion compiles only while that stays so.
	c, err := NormalizeCard(Card(req))
	if err != nil {
		return CardResponse{}, badCard(err)
	}
	card, err := s.repo.AddCard(ctx, setID, userID, c)
	if err != nil {
		return CardResponse{}, cardError(fmt.Errorf("add a card to set %d: %w", setID, err))
	}
	return cardOf(card), nil
}

// setFor is the child-row check of a set (see workspace.CheckRole): a set
// that does not exist, and one in a workspace the user is not in, are the
// same 404.
func (s *Service) setFor(ctx context.Context, userID, id int64, p workspace.Permission) (db.GetFlashcardSetForUserRow, error) {
	row, err := s.repo.GetSetForUser(ctx, id, userID)
	if err != nil {
		return db.GetFlashcardSetForUserRow{}, setNotFound(fmt.Errorf("get set %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(row.Role), p); err != nil {
		return db.GetFlashcardSetForUserRow{}, err
	}
	return row, nil
}

// cardFor is the child-row check of a card, through its set.
func (s *Service) cardFor(ctx context.Context, userID, id int64, p workspace.Permission) (db.GetFlashcardForUserRow, error) {
	row, err := s.repo.GetCardForUser(ctx, id, userID)
	if err != nil {
		return db.GetFlashcardForUserRow{}, cardError(fmt.Errorf("get card %d for user %d: %w", id, userID, err))
	}
	if err := workspace.CheckRole(workspace.Role(row.Role), p); err != nil {
		return db.GetFlashcardForUserRow{}, err
	}
	return row, nil
}

// setNotFound turns ErrSetNotFound into the 404 the client gets, and returns
// any other error as it is, for a 500.
func setNotFound(err error) error {
	if errors.Is(err, ErrSetNotFound) {
		return response.NotFound("Flashcard set not found")
	}
	return err
}

// cardError turns every error of a card's change into the answer the client
// gets: the set or the card that cannot be found (404), a front that the set
// has already, a set that is full (409). Any other error stays as it is, for
// a 500.
func cardError(err error) error {
	switch {
	case errors.Is(err, ErrCardNotFound):
		return response.NotFound("Flashcard not found")
	case errors.Is(err, ErrDuplicateFront):
		return response.Conflict("This set already has a card with the same front")
	case errors.Is(err, ErrSetFull):
		return response.Conflict(fmt.Sprintf("This set has reached the limit of %d cards", maxCards))
	}
	return setNotFound(err)
}

// badCard is the 400 for a card that breaks a rule of NormalizeCard: its
// message says which.
func badCard(err error) error {
	var bad *InvalidError
	if errors.As(err, &bad) {
		return response.BadRequest(bad.Message)
	}
	return err
}

// uniqueIDs is ids without repeats, in the order they first come.
func uniqueIDs(ids []int64) []int64 {
	seen := make(map[int64]bool, len(ids))
	list := make([]int64, 0, len(ids))
	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			list = append(list, id)
		}
	}
	return list
}

package flashcard

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/aytan04/studya/internal/database"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/workbench"
	"github.com/aytan04/studya/internal/workspace"
)

// The repository's errors. The service turns each into the answer the
// client gets.
var (
	// ErrSetNotFound: there is no such set, or the user is not in its
	// workspace, or a write found none it may change. All look the same.
	ErrSetNotFound = errors.New("flashcard set not found")
	// ErrCardNotFound: there is no such card, or the user is not in its
	// workspace; or a write found it no longer in its set.
	ErrCardNotFound = errors.New("flashcard not found")
	// ErrDuplicateFront: another card of the set has the same front (see
	// textKey).
	ErrDuplicateFront = errors.New("the set already has a card with the same front")
	// ErrSetFull: the set has maxCards cards already.
	ErrSetFull = errors.New("the set has reached its limit of cards")
)

// queriesRepository is the Repository on the sqlc queries.
type queriesRepository struct {
	conn database.Conn // for transactions
	q    *db.Queries   // on conn, for everything else
}

// NewRepository returns the Repository on conn: the connection pool, or in
// tests a transaction, inside which the writes use a savepoint.
func NewRepository(conn database.Conn) Repository {
	return queriesRepository{conn: conn, q: db.New(conn)}
}

func (r queriesRepository) GetMembership(ctx context.Context, workspaceID, userID int64) (workspace.Role, error) {
	role, err := r.q.GetMembership(ctx, db.GetMembershipParams{WorkspaceID: workspaceID, UserID: userID})
	return workspace.Role(role), noRowsAs(err, workspace.ErrNotMember)
}

// GetWorkbenchForUser gives workbench.ErrNotFound when there is no such
// workbench, or the user is not in its workspace.
func (r queriesRepository) GetWorkbenchForUser(ctx context.Context, workbenchID, userID int64) (db.GetWorkbenchForUserRow, error) {
	w, err := r.q.GetWorkbenchForUser(ctx, db.GetWorkbenchForUserParams{ID: workbenchID, UserID: userID})
	return w, noRowsAs(err, workbench.ErrNotFound)
}

func (r queriesRepository) ListWorkbenchFiles(ctx context.Context, workbenchID int64) ([]resource.Resource, error) {
	rows, err := r.q.ListWorkbenchFilesForAI(ctx, workbenchID)
	if err != nil {
		return nil, err
	}
	files := make([]resource.Resource, 0, len(rows))
	for _, row := range rows {
		// The conversion compiles only while the query returns the columns of
		// GetResourceForProcessing.
		files = append(files, resource.Resource(row))
	}
	return files, nil
}

func (r queriesRepository) ListResourceFiles(ctx context.Context, workspaceID int64, ids []int64) ([]resource.Resource, error) {
	rows, err := r.q.ListResourcesForAI(ctx, db.ListResourcesForAIParams{Ids: ids, WorkspaceID: workspaceID})
	if err != nil {
		return nil, err
	}
	files := make([]resource.Resource, 0, len(rows))
	for _, row := range rows {
		// As in ListWorkbenchFiles.
		files = append(files, resource.Resource(row))
	}
	return files, nil
}

// CreateSet makes the set with its cards in one transaction: all of it
// happens, or none of it.
//
//  1. CreateFlashcardSet inserts the set, only while the user may edit the
//     workspace: the rule again, in SQL. No row: the workspace was deleted,
//     or the user's role was taken away, since the service checked it, so
//     workspace.ErrNotFound.
//  2. The cards are inserted one by one, at the positions 0, 1, 2, …, so
//     their ids keep the AI's order too.
func (r queriesRepository) CreateSet(ctx context.Context, workspaceID, userID int64, title, description string, cards []Card) (db.FlashcardSet, []db.Flashcard, error) {
	var (
		set  db.FlashcardSet
		rows []db.Flashcard
	)
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		var err error
		set, err = q.CreateFlashcardSet(ctx, db.CreateFlashcardSetParams{
			WorkspaceID: workspaceID, UserID: userID, Title: title, Description: description,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return workspace.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("insert the set: %w", err)
		}
		rows = make([]db.Flashcard, 0, len(cards))
		for i, c := range cards {
			row, err := q.CreateFlashcard(ctx, db.CreateFlashcardParams{
				SetID: set.ID, Front: c.Front, Back: c.Back,
				Position: int32(i), //nolint:gosec // G115: a generation makes at most 50 cards
			})
			if err != nil {
				return fmt.Errorf("insert card %d of %d: %w", i+1, len(cards), err)
			}
			rows = append(rows, row)
		}
		return nil
	})
	if err != nil {
		return db.FlashcardSet{}, nil, err
	}
	return set, rows, nil
}

func (r queriesRepository) ListSets(ctx context.Context, workspaceID int64) ([]db.ListFlashcardSetsRow, error) {
	return r.q.ListFlashcardSets(ctx, workspaceID)
}

// GetSetForUser gives ErrSetNotFound when there is no such set, or the user
// is not in its workspace.
func (r queriesRepository) GetSetForUser(ctx context.Context, id, userID int64) (db.GetFlashcardSetForUserRow, error) {
	row, err := r.q.GetFlashcardSetForUser(ctx, db.GetFlashcardSetForUserParams{ID: id, UserID: userID})
	return row, noRowsAs(err, ErrSetNotFound)
}

func (r queriesRepository) Cards(ctx context.Context, setID int64) ([]db.Flashcard, error) {
	return r.q.ListFlashcards(ctx, setID)
}

// UpdateSet gives ErrSetNotFound when there is no such set, or the user may
// not change it.
func (r queriesRepository) UpdateSet(ctx context.Context, id, userID int64, title, description string) (db.ListFlashcardSetsRow, error) {
	row, err := r.q.UpdateFlashcardSet(ctx, db.UpdateFlashcardSetParams{ID: id, UserID: userID, Title: title, Description: description})
	// The conversion compiles only while both queries return the same columns.
	return db.ListFlashcardSetsRow(row), noRowsAs(err, ErrSetNotFound)
}

// DeleteSet gives ErrSetNotFound when it deleted nothing: there is no such
// set, or the user may not delete it.
func (r queriesRepository) DeleteSet(ctx context.Context, id, userID int64) error {
	n, err := r.q.DeleteFlashcardSet(ctx, db.DeleteFlashcardSetParams{ID: id, UserID: userID})
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrSetNotFound
	}
	return nil
}

// GetCardForUser gives ErrCardNotFound when there is no such card, or the
// user is not in its workspace.
func (r queriesRepository) GetCardForUser(ctx context.Context, id, userID int64) (db.GetFlashcardForUserRow, error) {
	row, err := r.q.GetFlashcardForUser(ctx, db.GetFlashcardForUserParams{ID: id, UserID: userID})
	return row, noRowsAs(err, ErrCardNotFound)
}

// UpdateCard writes c over the card of the set, and moves the card to
// position when that is not nil, in one transaction:
//
//  1. lockSet: the set, only while the user may edit it (else
//     ErrSetNotFound), locked until the end and marked as changed, and its
//     cards in their order.
//  2. The card must be one of them (else ErrCardNotFound: it was deleted
//     meanwhile), and no other card may have c's front (else
//     ErrDuplicateFront).
//  3. The new front and back.
//  4. With a position, the card moves there (moveTo), and the set's cards
//     are numbered 0, 1, 2, … again, which also closes the gaps that deletes
//     leave. Without gaps, that is the same as shifting the cards between
//     the old and the new position by one.
//
// It returns the card as it is then.
func (r queriesRepository) UpdateCard(ctx context.Context, setID, cardID, userID int64, c Card, position *int) (db.Flashcard, error) {
	var card db.Flashcard
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		cards, err := lockSet(ctx, q, setID, userID)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(cards, func(x db.Flashcard) bool { return x.ID == cardID }) {
			return ErrCardNotFound
		}
		key := textKey(c.Front)
		if slices.ContainsFunc(cards, func(x db.Flashcard) bool { return x.ID != cardID && textKey(x.Front) == key }) {
			return ErrDuplicateFront
		}
		if _, err := q.UpdateFlashcard(ctx, db.UpdateFlashcardParams{ID: cardID, SetID: setID, Front: c.Front, Back: c.Back}); err != nil {
			return fmt.Errorf("update the card: %w", err)
		}
		if position != nil {
			ids := make([]int64, 0, len(cards))
			for _, x := range cards {
				ids = append(ids, x.ID)
			}
			if err := q.SetFlashcardPositions(ctx, db.SetFlashcardPositionsParams{SetID: setID, Ids: moveTo(ids, cardID, *position)}); err != nil {
				return fmt.Errorf("move the card: %w", err)
			}
		}
		card, err = q.GetFlashcard(ctx, cardID)
		if err != nil {
			return fmt.Errorf("read the card: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Flashcard{}, err
	}
	return card, nil
}

// DeleteCard deletes the card of the set, in one transaction after the
// set's lock (touchSet), which marks the set as changed. The other cards
// keep their positions: a gap is fine. ErrSetNotFound: the user may not
// change the set; ErrCardNotFound: the set has no such card (any more).
func (r queriesRepository) DeleteCard(ctx context.Context, setID, cardID, userID int64) error {
	return database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		if err := touchSet(ctx, q, setID, userID); err != nil {
			return err
		}
		n, err := q.DeleteFlashcard(ctx, db.DeleteFlashcardParams{ID: cardID, SetID: setID})
		if err != nil {
			return fmt.Errorf("delete the card: %w", err)
		}
		if n == 0 {
			return ErrCardNotFound
		}
		return nil
	})
}

// AddCard puts c at the end of the set (the highest position + 1), in one
// transaction with the set's lock (lockSet), so that two cards added at the
// same moment get two positions, and the limit holds. ErrSetNotFound: the
// user may not change the set; ErrSetFull: it has maxCards cards;
// ErrDuplicateFront: one of them has c's front.
func (r queriesRepository) AddCard(ctx context.Context, setID, userID int64, c Card) (db.Flashcard, error) {
	var card db.Flashcard
	err := database.WithTx(ctx, r.conn, func(q *db.Queries) error {
		cards, err := lockSet(ctx, q, setID, userID)
		if err != nil {
			return err
		}
		if len(cards) >= maxCards {
			return ErrSetFull
		}
		key := textKey(c.Front)
		next := int32(0)
		for _, x := range cards {
			if textKey(x.Front) == key {
				return ErrDuplicateFront
			}
			next = max(next, x.Position+1)
		}
		card, err = q.CreateFlashcard(ctx, db.CreateFlashcardParams{SetID: setID, Front: c.Front, Back: c.Back, Position: next})
		if err != nil {
			return fmt.Errorf("insert the card: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Flashcard{}, err
	}
	return card, nil
}

// touchSet is the first step of every change of a set's cards:
// LockFlashcardSet, which finds the set only while the user may edit its
// workspace (the rule again, in SQL), marks it as changed, and locks its row
// until the transaction ends. So the changes of one set run one after the
// other. No row: ErrSetNotFound.
func touchSet(ctx context.Context, q *db.Queries, setID, userID int64) error {
	_, err := q.LockFlashcardSet(ctx, db.LockFlashcardSetParams{ID: setID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSetNotFound
	}
	if err != nil {
		return fmt.Errorf("lock the set: %w", err)
	}
	return nil
}

// lockSet is touchSet, and then the set's cards in their order, as they are
// once the lock is held.
func lockSet(ctx context.Context, q *db.Queries, setID, userID int64) ([]db.Flashcard, error) {
	if err := touchSet(ctx, q, setID, userID); err != nil {
		return nil, err
	}
	cards, err := q.ListFlashcards(ctx, setID)
	if err != nil {
		return nil, fmt.Errorf("list the cards: %w", err)
	}
	return cards, nil
}

// noRowsAs turns the missing row pgx reports into sentinel.
func noRowsAs(err, sentinel error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return sentinel
	}
	return err
}

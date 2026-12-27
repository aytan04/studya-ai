package flashcard

import (
	"time"

	"github.com/aytan04/studya/internal/db"
)

// The request and response bodies of the flashcard endpoints. Times go out
// in UTC.

// GenerateRequest is the body of POST /flashcards/sets. It names the
// workspace, and the files that the AI reads: those linked to one of its
// workbenches (WorkbenchID), or some of its resources (ResourceIDs), never
// both. Count is how many cards to make: 20 when it is 0 (left out). Title,
// when given, is the set's title; else the model suggests one. Language and
// Instructions are as for questions.
type GenerateRequest struct {
	WorkspaceID  int64   `json:"workspaceId" binding:"required,gt=0"`
	WorkbenchID  int64   `json:"workbenchId" binding:"omitempty,gt=0"`
	ResourceIDs  []int64 `json:"resourceIds" binding:"omitempty,max=10,dive,gt=0"`
	Count        int     `json:"count" binding:"omitempty,min=5,max=50"`
	Title        string  `json:"title" binding:"omitempty,max=200"`
	Language     string  `json:"language" binding:"omitempty,max=30"`
	Instructions string  `json:"instructions" binding:"omitempty,max=500"`
}

// GenerateResponse is the answer of POST /flashcards/sets: how many cards
// were asked for and made, and the new set with its cards. Created may be
// lower than Requested when the AI gave too few good cards: that is no
// error.
type GenerateResponse struct {
	Requested int       `json:"requested"`
	Created   int       `json:"created"`
	Set       SetDetail `json:"set"`
}

// ListQuery is the query of GET /flashcards/sets?workspaceId=, which the
// handler binds with c.ShouldBindQuery.
type ListQuery struct {
	WorkspaceID int64 `form:"workspaceId" binding:"required,gt=0"`
}

// UpdateSetRequest is the body of PATCH /flashcards/sets/:id. A field that
// is left out keeps its value, but one of them must be sent. The title is
// trimmed, and must not be empty then; the description is trimmed, and may
// be empty.
type UpdateSetRequest struct {
	Title       *string `json:"title" binding:"omitempty,max=200"`
	Description *string `json:"description" binding:"omitempty,max=1000"`
}

// empty reports whether the request changes nothing.
func (r UpdateSetRequest) empty() bool {
	return r.Title == nil && r.Description == nil
}

// UpdateCardRequest is the body of PATCH /flashcards/cards/:id. A field that
// is left out keeps its value, but one of them must be sent. The card that
// results must follow the rules (see NormalizeCard). Position is the card's
// new place in the set, from 0: the card moves there, and a position past
// the last card puts it last.
type UpdateCardRequest struct {
	Front    *string `json:"front" binding:"omitempty,max=300"`
	Back     *string `json:"back" binding:"omitempty,max=1000"`
	Position *int    `json:"position" binding:"omitempty,min=0"`
}

// empty reports whether the request changes nothing.
func (r UpdateCardRequest) empty() bool {
	return r.Front == nil && r.Back == nil && r.Position == nil
}

// AddCardRequest is the body of POST /flashcards/sets/:id/cards: a card
// that a user writes. It goes at the end of the set.
type AddCardRequest struct {
	Front string `json:"front" binding:"required,max=300"`
	Back  string `json:"back" binding:"required,max=1000"`
}

// SetResponse is a set as the API sends it: an item of the list, and the
// answer of PATCH. CardCount is how many cards it has. CreatedByID is null
// once its creator has deleted their account.
type SetResponse struct {
	ID          int64     `json:"id"`
	WorkspaceID int64     `json:"workspaceId"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	CardCount   int64     `json:"cardCount"`
	CreatedByID *int64    `json:"createdById"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// SetDetail is a set with its cards, in their order: the answer of GET
// /flashcards/sets/:id, and the set of POST /flashcards/sets. SetResponse is
// embedded: its fields go out in the same JSON object, before "cards".
type SetDetail struct {
	SetResponse
	Cards []CardResponse `json:"cards"`
}

// CardResponse is a card as the API sends it. Position is its place in the
// set: a set lists its cards by position, then by id.
type CardResponse struct {
	ID        int64     `json:"id"`
	SetID     int64     `json:"setId"`
	Front     string    `json:"front"`
	Back      string    `json:"back"`
	Position  int32     `json:"position"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// setOf is the SetResponse of a row of ListFlashcardSets. The rows of
// UpdateFlashcardSet convert to that type: they hold the same columns.
func setOf(r db.ListFlashcardSetsRow) SetResponse {
	return SetResponse{
		ID:          r.ID,
		WorkspaceID: r.WorkspaceID,
		Title:       r.Title,
		Description: r.Description,
		CardCount:   r.CardCount,
		CreatedByID: r.CreatedByID,
		CreatedAt:   r.CreatedAt.UTC(),
		UpdatedAt:   r.UpdatedAt.UTC(),
	}
}

// setsOf never returns nil, so no sets go out as [], not null.
func setsOf(rows []db.ListFlashcardSetsRow) []SetResponse {
	list := make([]SetResponse, 0, len(rows))
	for _, r := range rows {
		list = append(list, setOf(r))
	}
	return list
}

// detailOf is the set s with its cards, in their order.
func detailOf(s db.FlashcardSet, cards []db.Flashcard) SetDetail {
	return SetDetail{
		SetResponse: setOf(db.ListFlashcardSetsRow{
			ID: s.ID, WorkspaceID: s.WorkspaceID, Title: s.Title, Description: s.Description,
			CreatedByID: s.CreatedByID, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, CardCount: int64(len(cards)),
		}),
		Cards: cardsOf(cards),
	}
}

func cardOf(c db.Flashcard) CardResponse {
	return CardResponse{
		ID:        c.ID,
		SetID:     c.SetID,
		Front:     c.Front,
		Back:      c.Back,
		Position:  c.Position,
		CreatedAt: c.CreatedAt.UTC(),
		UpdatedAt: c.UpdatedAt.UTC(),
	}
}

// cardsOf never returns nil, so no cards go out as [], not null.
func cardsOf(rows []db.Flashcard) []CardResponse {
	list := make([]CardResponse, 0, len(rows))
	for _, c := range rows {
		list = append(list, cardOf(c))
	}
	return list
}

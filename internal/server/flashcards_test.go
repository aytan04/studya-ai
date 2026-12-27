package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/db"
	"github.com/aytan04/studya/internal/extract/extracttest"
	"github.com/aytan04/studya/internal/flashcard"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/server"
	"github.com/aytan04/studya/internal/server/servertest"
	"github.com/aytan04/studya/internal/testutil"
	"github.com/aytan04/studya/internal/workbench"
)

// cardsAnswer is an answer of the fake model to a flashcard generation: a
// title and n cards that follow the rules, of the given set, so that two
// sets never repeat each other.
func cardsAnswer(title string, set, n int) string {
	type card struct {
		Front string `json:"front"`
		Back  string `json:"back"`
	}
	cards := make([]card, 0, n)
	for i := range n {
		cards = append(cards, card{fmt.Sprintf("Hüceyrənin %d-ci hissəsi (dəst %d) nə edir?", i+1, set), fmt.Sprintf("İş %d.", i+1)})
	}
	b, _ := json.Marshal(map[string]any{"title": title, "description": "Hüceyrənin hissələri.", "cards": cards})
	return string(b)
}

// questionsAnswer is an answer of the fake model to a question generation:
// 10 true_false questions of the given set.
func questionsAnswer(set int) string {
	type question struct {
		Type          string   `json:"type"`
		Difficulty    string   `json:"difficulty"`
		Text          string   `json:"text"`
		Options       []string `json:"options"`
		CorrectAnswer string   `json:"correctAnswer"`
		Explanation   string   `json:"explanation"`
	}
	list := make([]question, 0, 10)
	for i := range 10 {
		list = append(list, question{"true_false", "medium", fmt.Sprintf("Statement %d of set %d is about cells.", i+1, set),
			[]string{"True", "False"}, "True", "Page 1."})
	}
	b, _ := json.Marshal(map[string]any{"questions": list})
	return string(b)
}

// readyWorkbench makes a workbench of the workspace with one linked file
// that is done, with a Gemini copy for two days: the AI routes can use it at
// once. It returns the workbench's id and the file's.
func readyWorkbench(t *testing.T, srv *servertest.Server, workspaceID int64) (int64, int64) {
	t.Helper()
	wb := testutil.NewWorkbench(t, srv.Pool, workspaceID).ID
	name, uri := "files/ready", "https://gemini.test/files/ready"
	expires := time.Now().Add(47 * time.Hour)
	file := testutil.NewResource(t, srv.Pool, workspaceID, "done", func(r *db.Resource) {
		r.GeminiFileName, r.GeminiFileUri, r.GeminiExpiresAt = &name, &uri, &expires
	}).ID
	if _, err := db.New(srv.Pool).LinkWorkbenchResources(t.Context(), db.LinkWorkbenchResourcesParams{
		WorkbenchID: wb, ResourceIds: []int64{file}, WorkspaceID: workspaceID,
	}); err != nil {
		t.Fatal(err)
	}
	return wb, file
}

// The check list of the spec, through the real router on the real
// database, with a PDF that the real processor reads: A (the owner) makes
// sets from a workbench and from a resource, moves, edits and adds cards; B
// (a member) reads and may not edit; C (an outsider) finds nothing.
func TestFlashcardsThroughTheRouter(t *testing.T) {
	srv := servertest.New(t, servertest.Options{})
	pool := srv.Pool
	a, b, c := testutil.NewUser(t, pool), testutil.NewUser(t, pool), testutil.NewUser(t, pool)
	ws := testutil.NewWorkspace(t, pool, a.ID).ID
	testutil.AddMember(t, pool, ws, b.ID, "member")
	asA, asB, asC := srv.Token(t, a.ID), srv.Token(t, b.ID), srv.Token(t, c.ID)

	// A uploads a PDF, which the processor reads and copies to (the fake)
	// Gemini, and links it to a workbench.
	pdf := testutil.Data[resource.ResourceResponse](t, testutil.MustStatus(t,
		srv.Upload(t, asA, ws, "huceyre.pdf", string(extracttest.PDF("Hüceyrə canlıların ən kiçik vahididir."))), http.StatusCreated)).ID
	srv.WaitProcessed(t, asA, pdf)
	wb := testutil.Data[workbench.WorkbenchResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/workbenches", asA,
		map[string]any{"workspaceId": ws, "name": "Biologiya"}), http.StatusCreated)).ID
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodPut, fmt.Sprintf("/api/v1/workbenches/%d/resources", wb), asA,
		map[string][]int64{"resourceIds": {pdf}}))

	// 2. From the workbench: 20 cards at the positions 0 to 19, with the
	// model's title; the model read the PDF's Gemini copy.
	srv.AI.Text = cardsAnswer("Hüceyrə biologiyası", 1, 20)
	res := testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/flashcards/sets", asA,
		map[string]any{"workspaceId": ws, "workbenchId": wb}), http.StatusCreated)
	made := testutil.Data[flashcard.GenerateResponse](t, res)
	if made.Requested != 20 || made.Created != 20 || len(made.Set.Cards) != 20 || made.Set.Title != "Hüceyrə biologiyası" || made.Set.CardCount != 20 {
		t.Fatalf("POST: requested %d, created %d, %d cards, title %q", made.Requested, made.Created, len(made.Set.Cards), made.Set.Title)
	}
	for i, card := range made.Set.Cards {
		if card.Position != int32(i) { //nolint:gosec // G115: 20 cards
			t.Errorf("card %d is at %d", i, card.Position)
		}
	}
	uploads := srv.Gemini.Uploads()
	calls := srv.AI.Calls()
	if len(uploads) != 1 || len(calls) != 1 || !slices.Equal(calls[0].Request.FileURIs, []ai.FileRef{uploads[0].File.Ref()}) {
		t.Errorf("%d AI calls %+v; want one, which reads the PDF's copy, of the uploads %+v", len(calls), calls, uploads)
	}
	setPath := fmt.Sprintf("/api/v1/flashcards/sets/%d", made.Set.ID)

	// 4. From the resource, 10 cards, with A's title.
	srv.AI.Text = cardsAnswer("The model's title", 2, 20)
	other := testutil.Data[flashcard.GenerateResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/flashcards/sets", asA,
		map[string]any{"workspaceId": ws, "resourceIds": []int64{pdf}, "count": 10, "title": "Chapter 1"}), http.StatusCreated))
	if other.Created != 10 || len(other.Set.Cards) != 10 || other.Set.Title != "Chapter 1" {
		t.Errorf("from the resource: created %d, title %q; want 10 and Chapter 1", other.Created, other.Set.Title)
	}

	// 5. A card moved to position 0 comes first.
	seventh := made.Set.Cards[7].ID
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodPatch, fmt.Sprintf("/api/v1/flashcards/cards/%d", seventh), asA, `{"position":0}`))
	got := testutil.Data[flashcard.SetDetail](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, setPath, asA, nil)))
	if got.Cards[0].ID != seventh || got.Cards[1].ID != made.Set.Cards[0].ID || got.Cards[8].ID != made.Set.Cards[8].ID {
		t.Errorf("after the move: first %d, second %d, ninth %d; want card 7, then 0, and 8 in its place", got.Cards[0].ID, got.Cards[1].ID, got.Cards[8].ID)
	}

	// 6. An empty front is a 400.
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPatch, fmt.Sprintf("/api/v1/flashcards/cards/%d", seventh), asA, `{"front":"","back":"x"}`),
		http.StatusBadRequest, "Front must be 3 to 300 characters")

	// 7. A card added by hand goes at the end; the same front again is a 409.
	added := testutil.Data[flashcard.CardResponse](t, testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, setPath+"/cards", asA,
		map[string]string{"front": "Azərbaycanın paytaxtı?", "back": "Bakı"}), http.StatusCreated))
	got = testutil.Data[flashcard.SetDetail](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, setPath, asA, nil)))
	if last := got.Cards[len(got.Cards)-1]; last.ID != added.ID || last.Front != "Azərbaycanın paytaxtı?" || got.CardCount != 21 {
		t.Errorf("the added card %+v; want it last, of 21", last)
	}
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, setPath+"/cards", asA, map[string]string{"front": "AZƏRBAYCANIN PAYTAXTI", "back": "Baki"}),
		http.StatusConflict, "This set already has a card with the same front")

	// 8. B reads it, and may not edit it; C finds nothing.
	testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet, setPath, asB, nil))
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPatch, setPath, asB, `{"title":"Mine"}`), http.StatusForbidden, "You don't have permission to do this")
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodGet, setPath, asC, nil), http.StatusNotFound, "Flashcard set not found")

	// The list holds both sets, the last changed first; a delete takes the
	// cards with the set.
	list := testutil.Data[[]flashcard.SetResponse](t, testutil.MustOK(t, testutil.Do(t, srv, http.MethodGet,
		fmt.Sprintf("/api/v1/flashcards/sets?workspaceId=%d", ws), asB, nil)))
	if len(list) != 2 || list[0].ID != made.Set.ID || list[0].CardCount != 21 || list[1].ID != other.Set.ID || list[1].CardCount != 10 {
		t.Errorf("the list: %+v; want the first set (21 cards, changed last), then the second (10)", list)
	}
	res = testutil.MustOK(t, testutil.Do(t, srv, http.MethodDelete, setPath, asA, nil))
	if string(res.Data) != `{"message":"Flashcard set deleted"}` {
		t.Errorf("the delete answered %s", res.Data)
	}
	var left int
	if err := pool.QueryRow(t.Context(), "SELECT count(*) FROM flashcards WHERE set_id = $1", made.Set.ID).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d cards left after the delete (%v), want none", left, err)
	}
}

// The "ai-generate" limit is one budget for every AI generation: after 10
// generations of questions in an hour, a flashcard generation is a 429 too,
// and it does not reach the AI.
func TestFlashcardsShareTheAIGenerateLimit(t *testing.T) {
	srv := servertest.New(t, servertest.Options{RateLimit: true})
	owner := testutil.NewUser(t, srv.Pool)
	ws := testutil.NewWorkspace(t, srv.Pool, owner.ID).ID
	wb, _ := readyWorkbench(t, srv, ws)
	token := srv.Token(t, owner.ID)
	for i := range 10 {
		srv.AI.Text = questionsAnswer(i)
		testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/questions", token, map[string]any{"workbenchId": wb}), http.StatusCreated)
	}
	srv.AI.Text = cardsAnswer("Cells", 1, 20)
	res := testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/flashcards/sets", token,
		map[string]any{"workspaceId": ws, "workbenchId": wb}), http.StatusTooManyRequests, "Too many requests, try again later")
	if res.Header.Get("Retry-After") == "" {
		t.Error("the 429 has no Retry-After")
	}
	if n := len(srv.AI.Calls()); n != 10 {
		t.Errorf("%d AI calls, want the 10 of the questions only", n)
	}
	var sets int
	if err := srv.Pool.QueryRow(t.Context(), "SELECT count(*) FROM flashcard_sets WHERE workspace_id = $1", ws).Scan(&sets); err != nil || sets != 0 {
		t.Errorf("%d sets (%v), want none", sets, err)
	}
}

// gate holds the first GenerateJSON call until release is closed, and
// closes entered when that call comes. The calls after it pass at once.
type gate struct {
	ai.Generator
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (g *gate) GenerateJSON(ctx context.Context, req ai.Request, schema *ai.Schema, out any) error {
	if g.calls.Add(1) == 1 {
		close(g.entered)
		select {
		case <-g.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return g.Generator.GenerateJSON(ctx, req, schema, out)
}

// Two generations at once by one user in one workspace: the second is a
// 409, while the first one runs, on the real lock in (mini)Redis. Another
// user of the workspace is not stopped by it.
func TestTwoFlashcardGenerationsAtOnce(t *testing.T) {
	g := &gate{entered: make(chan struct{}), release: make(chan struct{})}
	srv := servertest.New(t, servertest.Options{Change: func(d *server.Deps) {
		g.Generator = d.AI
		d.AI = g
	}})
	owner, editor := testutil.NewUser(t, srv.Pool), testutil.NewUser(t, srv.Pool)
	ws := testutil.NewWorkspace(t, srv.Pool, owner.ID).ID
	testutil.AddMember(t, srv.Pool, ws, editor.ID, "editor")
	wb, _ := readyWorkbench(t, srv, ws)
	srv.AI.Text = cardsAnswer("Cells", 1, 20)
	body := map[string]any{"workspaceId": ws, "workbenchId": wb}

	first := make(chan testutil.Result, 1)
	go func() {
		first <- testutil.Do(t, srv, http.MethodPost, "/api/v1/flashcards/sets", srv.Token(t, owner.ID), body)
	}()
	<-g.entered
	testutil.MustFail(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/flashcards/sets", srv.Token(t, owner.ID), body),
		http.StatusConflict, "A flashcard set is already being generated")
	testutil.MustStatus(t, testutil.Do(t, srv, http.MethodPost, "/api/v1/flashcards/sets", srv.Token(t, editor.ID), body), http.StatusCreated)
	close(g.release)
	if res := <-first; res.Status != http.StatusCreated {
		t.Errorf("the first generation: %v, want 201", res)
	}
	if n := g.calls.Load(); n != 2 {
		t.Errorf("%d AI calls, want 2: the owner's first one and the editor's", n)
	}
	for _, userID := range []int64{owner.ID, editor.ID} {
		if key := fmt.Sprintf("ai:gen:flashcards:workspace:%d:user:%d", ws, userID); srv.Redis.Exists(key) {
			t.Errorf("the lock %s is still held", key)
		}
	}
}

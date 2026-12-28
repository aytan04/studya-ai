package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/aitest"
	"github.com/aytan04/studya/internal/resource"
	"github.com/aytan04/studya/internal/ws"
)

// The fakes of the tutor's tests, besides fakeRepo.

// fakeLocker is the Locker in memory: a key is held until its unlock.
type fakeLocker struct {
	mu      sync.Mutex
	held    map[string]bool
	taken   []string        // the keys taken, in order
	ttls    []time.Duration // their ttls
	unlocks int
	err     error // when set, Lock fails with it
}

func newFakeLocker() *fakeLocker {
	return &fakeLocker{held: map[string]bool{}}
}

func (l *fakeLocker) Lock(_ context.Context, key string, ttl time.Duration) (func(), bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return nil, false, l.err
	}
	if l.held[key] {
		return nil, false, nil
	}
	l.held[key] = true
	l.taken, l.ttls = append(l.taken, key), append(l.ttls, ttl)
	var once sync.Once
	return func() {
		once.Do(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			delete(l.held, key)
			l.unlocks++
		})
	}, true, nil
}

// isHeld reports whether the key is held.
func (l *fakeLocker) isHeld(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.held[key]
}

// fakeFiles is aigen.GeminiFiles: each resource gets the copy
// "gemini://<id>", but one in fail gets its error. block, when set, makes
// each copy wait for it, or for the end of ctx.
type fakeFiles struct {
	mu    sync.Mutex
	fail  map[int64]error
	asked []int64
	block chan struct{}
}

func (g *fakeFiles) EnsureGeminiFile(ctx context.Context, res resource.Resource) (ai.FileRef, error) {
	g.mu.Lock()
	g.asked = append(g.asked, res.ID)
	err, block := g.fail[res.ID], g.block
	g.mu.Unlock()
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			return ai.FileRef{}, ctx.Err()
		}
	}
	if err != nil {
		return ai.FileRef{}, err
	}
	return ai.FileRef{URI: fmt.Sprintf("gemini://%d", res.ID), MIMEType: "application/pdf"}, nil
}

// sent is one event that went to a user's sockets.
type sent struct {
	userID int64
	event  ws.Event
}

// fakeSender is the hub, as the tutor sees it: it keeps every event, and
// says each went to one socket.
type fakeSender struct {
	mu     sync.Mutex
	events []sent
}

func (s *fakeSender) SendToUser(userID int64, e ws.Event) (int, error) {
	if _, err := json.Marshal(e); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, sent{userID: userID, event: e})
	return 1, nil
}

// all is a copy of the events so far, in order.
func (s *fakeSender) all() []sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// names are the names of the events so far, in order.
func (s *fakeSender) names() []string {
	var list []string
	for _, e := range s.all() {
		list = append(list, e.event.Event)
	}
	return list
}

// last is the last event of the name, and false when none came.
func (s *fakeSender) last(name string) (ws.Event, bool) {
	all := s.all()
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].event.Event == name {
			return all[i].event, true
		}
	}
	return ws.Event{}, false
}

// chunks is the text of the chat:chunk events so far, in order.
func (s *fakeSender) chunks() []string {
	var list []string
	for _, e := range s.all() {
		if d, ok := e.event.Data.(ChunkData); ok {
			list = append(list, d.Chunk)
		}
	}
	return list
}

// fakeLimit counts "ai-chat": each user it is asked for, in order; err,
// when set, refuses them all.
type fakeLimit struct {
	mu      sync.Mutex
	counted []int64
	err     error
}

func (l *fakeLimit) count(_ context.Context, userID int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.counted = append(l.counted, userID)
	return l.err
}

func (l *fakeLimit) times() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.counted)
}

// tutorTest is a tutor on fakes, with a chat of member's in bench (titled
// "New chat", without messages) and a bench with two files ready.
type tutorTest struct {
	repo   *fakeRepo
	gen    *aitest.FakeGenerator
	locks  *fakeLocker
	limit  *fakeLimit
	files  *fakeFiles
	out    *fakeSender
	logs   *lockedBuffer
	tutor  *Tutor
	chatID int64
}

func newTutorTest(t *testing.T) *tutorTest {
	t.Helper()
	tt := &tutorTest{
		repo:  newFakeRepo(),
		gen:   &aitest.FakeGenerator{Chunks: []string{"Cells ", "are the ", "unit of life."}, StreamUsage: ai.Usage{InputTokens: 120, OutputTokens: 30, ThinkingTokens: 5}},
		locks: newFakeLocker(),
		limit: &fakeLimit{},
		files: &fakeFiles{fail: map[int64]error{}},
		out:   &fakeSender{},
		logs:  &lockedBuffer{},
	}
	tt.chatID, _ = tt.repo.add(member, bench, 0)
	tt.repo.setTitle(tt.chatID, defaultTitle)
	tt.repo.files[bench] = []resource.Resource{
		{ID: 501, WorkspaceID: wsID, MimeType: "application/pdf", ExtractionStatus: "done"},
		{ID: 502, WorkspaceID: wsID, MimeType: "image/png", ExtractionStatus: "skipped"},
	}
	logger := slog.New(slog.NewTextHandler(tt.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	tt.tutor = NewTutor(tt.repo, tt.files, tt.gen, tt.locks, tt.limit.count, tt.out, logger)
	return tt
}

// send is SendMessage of member, in the test's chat, with the id "r1".
func (tt *tutorTest) send(content string) error {
	return tt.tutor.SendMessage(context.Background(), member, tt.chatID, content, "r1")
}

// answerOf is the last message of the chat: the answer of the last question.
func (tt *tutorTest) answerOf(t *testing.T) MessageResponse {
	t.Helper()
	list := tt.repo.chatMessages(tt.chatID)
	if len(list) == 0 {
		t.Fatal("the chat has no messages")
	}
	return messageOf(list[len(list)-1])
}

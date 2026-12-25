package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/aytan04/studya/internal/ai"
	"github.com/aytan04/studya/internal/ai/fakeai"
	"github.com/aytan04/studya/internal/config"
)

// AI_PROVIDER=fake gives package fakeai's stand-ins, and a warning at
// startup that says so.
func TestNewAIFake(t *testing.T) {
	var logs bytes.Buffer
	model, files, err := newAI(context.Background(), &config.Config{AIProvider: config.AIProviderFake}, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := model.(*fakeai.Generator); !ok {
		t.Errorf("the model is a %T, want a *fakeai.Generator", model)
	}
	if _, ok := files.(*fakeai.FileStore); !ok {
		t.Errorf("the file store is a %T, want a *fakeai.FileStore", files)
	}
	if got := logs.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "AI_PROVIDER=fake: EVERY AI ANSWER IS MADE UP") {
		t.Errorf("the logs: %s; want the warning", got)
	}
}

// AI_PROVIDER=gemini gives one Gemini client for both. Without a key it
// sends nothing, and a warning says the Gemini steps are skipped.
func TestNewAIGeminiWithoutAKey(t *testing.T) {
	var logs bytes.Buffer
	cfg := &config.Config{AIProvider: config.AIProviderGemini, GeminiModel: "gemini-3.1-flash-lite"}
	model, files, err := newAI(context.Background(), cfg, slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	gemini, ok := model.(*ai.Gemini)
	if !ok || files != ai.FileStore(gemini) || gemini.Configured() {
		t.Errorf("got %T and %T; want one Gemini client, without a key", model, files)
	}
	if got := logs.String(); !strings.Contains(got, "GEMINI_API_KEY is not set") || strings.Contains(got, "AI_PROVIDER=fake") {
		t.Errorf("the logs: %s; want the warning about the key only", got)
	}
}

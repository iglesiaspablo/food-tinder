package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/iglesiaspablo/food-tinder/internal/config"
	storagemongo "github.com/iglesiaspablo/food-tinder/internal/storage/mongo"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func TestNew(t *testing.T) {
	// MONGO_TEST_URI, never MONGO_URI, so tests can't touch a real database.
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("MONGO_TEST_URI not set")
	}
	ctx := context.Background()
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	cfg := config.Config{MongoURI: uri, MongoDatabase: "foodtinder_test_" + hex.EncodeToString(b), DBTimeout: 5 * time.Second}
	t.Cleanup(func() {
		client, err := storagemongo.Connect(uri)
		if err != nil {
			t.Logf("cleanup connect: %v", err)
			return
		}
		_ = client.Database(cfg.MongoDatabase).Drop(ctx)
		_ = client.Disconnect(ctx)
	})

	h, closeFn, err := New(ctx, cfg, discardLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions", nil))
	if rec.Code != http.StatusCreated {
		t.Errorf("POST /sessions status = %d, body %s", rec.Code, rec.Body.String())
	}
	if err := closeFn(ctx); err != nil {
		t.Errorf("close: %v", err)
	}
}

func TestNew_BadURI(t *testing.T) {
	cfg := config.Config{MongoURI: "not-a-uri", MongoDatabase: "x", DBTimeout: time.Second}
	if _, _, err := New(context.Background(), cfg, discardLogger()); err == nil {
		t.Error("New with a bad URI succeeded, want an error")
	}
}

// An unreachable database must not stop the app from starting: on Lambda that
// would kill every cold start and API Gateway would answer with non-JSON errors.
func TestNew_UnreachableDB(t *testing.T) {
	cfg := config.Config{MongoURI: "mongodb://127.0.0.1:1", MongoDatabase: "x", DBTimeout: 300 * time.Millisecond}
	h, _, err := New(context.Background(), cfg, discardLogger())
	if err != nil {
		t.Fatalf("New with an unreachable database: %v", err)
	}

	for _, tc := range []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodGet, "/health", http.StatusServiceUnavailable, `"unavailable"`},
		{http.MethodPost, "/sessions", http.StatusInternalServerError, `"internal"`},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.code) {
			t.Errorf("%s %s = %d %s, want %d with code %s", tc.method, tc.path, rec.Code, rec.Body.String(), tc.status, tc.code)
		}
	}
}

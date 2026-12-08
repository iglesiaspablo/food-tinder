package mongo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"maps"
	"math"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

// These are integration tests: they need a real MongoDB, e.g. `make db-up`
// and MONGO_TEST_URI=mongodb://localhost:27017 (see `make test-integration`).

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// newTestRepo uses a fresh database dropped after the test; it skips unless
// MONGO_TEST_URI is set.
func newTestRepo(t *testing.T) *Repository {
	t.Helper()
	uri := os.Getenv("MONGO_TEST_URI")
	if uri == "" {
		t.Skip("MONGO_TEST_URI not set; skipping MongoDB integration test")
	}
	ctx := context.Background()
	client, err := Connect(uri)
	if err != nil {
		t.Fatalf("Connect() error = %v", err)
	}
	db := client.Database(randomDBName(t))
	t.Cleanup(func() {
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	})
	return NewRepository(db, 5*time.Second)
}

func randomDBName(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "foodtinder_test_" + hex.EncodeToString(b)
}

func mustUpsert(t *testing.T, r *Repository, v vote.Vote) vote.Vote {
	t.Helper()
	got, err := r.UpsertVote(context.Background(), v)
	if err != nil {
		t.Fatalf("UpsertVote(%+v) error = %v", v, err)
	}
	return got
}

func newVote(sessionID, productID string, score int, at time.Time) vote.Vote {
	return vote.Vote{SessionID: sessionID, ProductID: productID, Score: score, CreatedAt: at, UpdatedAt: at}
}

func TestSessions(t *testing.T) {
	r := newTestRepo(t)
	ctx := context.Background()

	if err := r.CreateSession(ctx, vote.Session{ID: "s1", CreatedAt: t0}); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	if ok, err := r.SessionExists(ctx, "s1"); err != nil || !ok {
		t.Errorf("SessionExists(s1) = %v, %v; want true, nil", ok, err)
	}
	if ok, err := r.SessionExists(ctx, "other"); err != nil || ok {
		t.Errorf("SessionExists(other) = %v, %v; want false, nil", ok, err)
	}
}

func TestUpsertVote_InsertThenUpdate(t *testing.T) {
	r := newTestRepo(t)
	t1 := t0.Add(time.Minute)

	first := mustUpsert(t, r, newVote("s1", "p1", 4, t0))
	if first.Score != 4 || !first.CreatedAt.Equal(t0) || !first.UpdatedAt.Equal(t0) {
		t.Errorf("insert returned %+v, want score 4 at t0", first)
	}

	second := mustUpsert(t, r, newVote("s1", "p1", 2, t1))
	if second.Score != 2 || !second.CreatedAt.Equal(t0) || !second.UpdatedAt.Equal(t1) {
		t.Errorf("update returned %+v, want score 2, CreatedAt t0, UpdatedAt t1", second)
	}
	if second.SessionID != "s1" || second.ProductID != "p1" {
		t.Errorf("update returned ids %q/%q, want s1/p1", second.SessionID, second.ProductID)
	}
}

// TestUpsertVote_Concurrent checks that racing first votes on a new pair don't
// surface the duplicate-key error.
func TestUpsertVote_Concurrent(t *testing.T) {
	r := newTestRepo(t)
	const n = 10

	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.UpsertVote(context.Background(), newVote("s1", "p1", 1+i%5, t0))
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Errorf("concurrent UpsertVote() error = %v", err)
		}
	}
	votes, err := r.ListVotes(context.Background(), "s1")
	if err != nil {
		t.Fatalf("ListVotes() error = %v", err)
	}
	if len(votes) != 1 {
		t.Errorf("ListVotes() returned %d votes, want 1", len(votes))
	}
}

func TestListVotes(t *testing.T) {
	r := newTestRepo(t)
	mustUpsert(t, r, newVote("s1", "b", 1, t0))
	mustUpsert(t, r, newVote("s1", "a", 2, t0))
	mustUpsert(t, r, newVote("s2", "c", 3, t0))

	votes, err := r.ListVotes(context.Background(), "s1")
	if err != nil {
		t.Fatalf("ListVotes() error = %v", err)
	}
	if len(votes) != 2 || votes[0].ProductID != "a" || votes[1].ProductID != "b" {
		t.Errorf("ListVotes(s1) = %+v, want products [a b]", votes)
	}

	none, err := r.ListVotes(context.Background(), "unknown")
	if err != nil || none == nil || len(none) != 0 {
		t.Errorf("ListVotes(unknown) = %#v, %v; want empty non-nil slice, nil", none, err)
	}
}

func TestAverageScores(t *testing.T) {
	r := newTestRepo(t)
	mustUpsert(t, r, newVote("s1", "p", 5, t0))
	mustUpsert(t, r, newVote("s2", "p", 4, t0))
	mustUpsert(t, r, newVote("s3", "p", 4, t0))
	mustUpsert(t, r, newVote("s1", "q", 2, t0))

	scores, err := r.AverageScores(context.Background())
	if err != nil {
		t.Fatalf("AverageScores() error = %v", err)
	}

	want := []vote.ProductScore{
		{ProductID: "p", AverageScore: 13.0 / 3, VoteCount: 3},
		{ProductID: "q", AverageScore: 2, VoteCount: 1},
	}
	if len(scores) != len(want) {
		t.Fatalf("AverageScores() = %+v, want %+v", scores, want)
	}
	for i, w := range want {
		got := scores[i]
		if got.ProductID != w.ProductID || got.VoteCount != w.VoteCount || math.Abs(got.AverageScore-w.AverageScore) > 1e-9 {
			t.Errorf("AverageScores()[%d] = %+v, want %+v", i, got, w)
		}
	}
}

func TestAverageScores_Empty(t *testing.T) {
	r := newTestRepo(t)

	scores, err := r.AverageScores(context.Background())
	if err != nil || scores == nil || len(scores) != 0 {
		t.Errorf("AverageScores() = %#v, %v; want empty non-nil slice, nil", scores, err)
	}
}

func TestScoreCounts(t *testing.T) {
	r := newTestRepo(t)
	mustUpsert(t, r, newVote("s1", "p", 4, t0))
	mustUpsert(t, r, newVote("s2", "p", 4, t0))
	mustUpsert(t, r, newVote("s3", "p", 5, t0))
	mustUpsert(t, r, newVote("s1", "q", 1, t0))

	counts, err := r.ScoreCounts(context.Background(), "p")
	if err != nil {
		t.Fatalf("ScoreCounts(p) error = %v", err)
	}
	if !maps.Equal(counts, map[int]int{4: 2, 5: 1}) {
		t.Errorf("ScoreCounts(p) = %v, want map[4:2 5:1]", counts)
	}

	none, err := r.ScoreCounts(context.Background(), "none")
	if err != nil || len(none) != 0 {
		t.Errorf("ScoreCounts(none) = %v, %v; want empty, nil", none, err)
	}
}

func TestEnsureIndexes_Idempotent(t *testing.T) {
	r := newTestRepo(t)

	for i := range 2 {
		if err := r.EnsureIndexes(context.Background()); err != nil {
			t.Errorf("EnsureIndexes() call %d error = %v", i+1, err)
		}
	}
	// A second repository on the same database finds the indexes already there.
	if err := NewRepository(r.db, time.Second).EnsureIndexes(context.Background()); err != nil {
		t.Errorf("EnsureIndexes() on a new repository error = %v", err)
	}
}

// The unique index is what keeps one vote per (session, product), so the first
// vote must create it even if startup could not.
func TestUpsertVote_CreatesUniqueIndex(t *testing.T) {
	r := newTestRepo(t)
	mustUpsert(t, r, newVote("s1", "p1", 3, t0))

	specs, err := r.votes().Indexes().ListSpecifications(context.Background())
	if err != nil {
		t.Fatalf("ListSpecifications() error = %v", err)
	}
	for _, s := range specs {
		if s.Name == "sessionId_1_productId_1" && s.Unique != nil && *s.Unique {
			return
		}
	}
	t.Errorf("no unique sessionId_1_productId_1 index after the first vote; got %+v", specs)
}

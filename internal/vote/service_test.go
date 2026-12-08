package vote_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/iglesiaspablo/food-tinder/internal/storage/memory"
	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

var t0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

var allowAll = vote.CatalogFunc(func(context.Context, string) (bool, error) { return true, nil })

// newService's clock is fixed at t0 and every product is on the machine.
func newService(t *testing.T) *vote.Service {
	t.Helper()
	svc := vote.NewService(memory.NewRepository(), allowAll)
	vote.SetClock(svc, func() time.Time { return t0 })
	return svc
}

func mustSession(t *testing.T, svc *vote.Service) string {
	t.Helper()
	s, _, err := svc.CreateSession(context.Background())
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	return s.ID
}

func mustToken(t *testing.T, svc *vote.Service) string {
	t.Helper()
	_, token, err := svc.CreateSession(context.Background())
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	return token
}

func mustVote(t *testing.T, svc *vote.Service, sessionID, productID string, score int) vote.Vote {
	t.Helper()
	v, err := svc.CastVote(context.Background(), sessionID, productID, score)
	if err != nil {
		t.Fatalf("CastVote(%q, %d) error = %v", productID, score, err)
	}
	return v
}

func TestCreateSession(t *testing.T) {
	ctx := context.Background()
	repo := memory.NewRepository()
	svc := vote.NewService(repo, allowAll)
	vote.SetClock(svc, func() time.Time { return t0 })

	s, token, err := svc.CreateSession(ctx)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}

	if !s.CreatedAt.Equal(t0) {
		t.Errorf("CreatedAt = %v, want %v", s.CreatedAt, t0)
	}
	// The token authenticates the session straight away.
	if id, err := svc.Authenticate(ctx, token); err != nil || id != s.ID {
		t.Errorf("Authenticate(token) = %q, %v; want %q, nil", id, err, s.ID)
	}
	// Only a hash of the token is stored, so whoever can read the database
	// can't use what they read to act as the session.
	if s.ID == token {
		t.Errorf("session id is the raw token %q", token)
	}
	if ok, _ := repo.SessionExists(ctx, token); ok {
		t.Error("repository stores the raw token as a session id")
	}
}

func TestCreateSession_UniqueTokens(t *testing.T) {
	svc := newService(t)

	a, b := mustToken(t, svc), mustToken(t, svc)

	if a == b {
		t.Errorf("two sessions got the same token %q", a)
	}
}

func TestAuthenticate_Rejects(t *testing.T) {
	svc := newService(t)
	token := mustToken(t, svc)

	tokens := map[string]string{
		"empty":                   "",
		"garbage":                 "not-a-token",
		"uuid":                    uuid.NewString(),
		"well-formed but unknown": strings.Repeat("A", len(token)),
		"padded":                  token + "=",
		"truncated":               token[:len(token)-1],
		"surrounding space":       " " + token,
	}
	for name, tok := range tokens {
		t.Run(name, func(t *testing.T) {
			if _, err := svc.Authenticate(context.Background(), tok); !errors.Is(err, vote.ErrUnauthorized) {
				t.Errorf("Authenticate(%q) error = %v, want ErrUnauthorized", tok, err)
			}
		})
	}
}

func TestCastVote_CreatesAndOverwrites(t *testing.T) {
	svc := newService(t)
	id := mustSession(t, svc)

	first := mustVote(t, svc, id, "p1", 4)
	if first.Score != 4 || !first.CreatedAt.Equal(t0) || !first.UpdatedAt.Equal(t0) {
		t.Errorf("first vote = %+v, want score 4 at t0", first)
	}

	t1 := t0.Add(time.Minute)
	vote.SetClock(svc, func() time.Time { return t1 })
	second := mustVote(t, svc, id, "p1", 2)
	if second.Score != 2 || !second.CreatedAt.Equal(t0) || !second.UpdatedAt.Equal(t1) {
		t.Errorf("second vote = %+v, want score 2, CreatedAt t0, UpdatedAt t1", second)
	}

	votes, err := svc.SessionVotes(context.Background(), id)
	if err != nil {
		t.Fatalf("SessionVotes() error = %v", err)
	}
	if len(votes) != 1 {
		t.Errorf("SessionVotes() returned %d votes, want 1: %+v", len(votes), votes)
	}
}

func TestCastVote_Validation(t *testing.T) {
	svc := newService(t)
	id := mustSession(t, svc)

	tests := []struct {
		name      string
		productID string
		score     int
		wantErr   bool
	}{
		{"empty product", "", 3, true},
		{"product too long", strings.Repeat("x", vote.MaxProductIDLength+1), 3, true},
		{"score below range", "p1", vote.MinScore - 1, true},
		{"score above range", "p1", vote.MaxScore + 1, true},
		{"min score", "p1", vote.MinScore, false},
		{"max score", "p1", vote.MaxScore, false},
		{"longest product", strings.Repeat("x", vote.MaxProductIDLength), 3, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.CastVote(context.Background(), id, tt.productID, tt.score)
			if tt.wantErr && !errors.Is(err, vote.ErrInvalidInput) {
				t.Errorf("CastVote() error = %v, want ErrInvalidInput", err)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("CastVote() error = %v, want nil", err)
			}
		})
	}
}

func TestCastVote_UnknownProduct(t *testing.T) {
	repo := memory.NewRepository()
	none := vote.CatalogFunc(func(context.Context, string) (bool, error) { return false, nil })
	svc := vote.NewService(repo, none)
	id := mustSession(t, svc)

	_, err := svc.CastVote(context.Background(), id, "p1", 3)

	if !errors.Is(err, vote.ErrUnknownProduct) {
		t.Errorf("CastVote() error = %v, want ErrUnknownProduct", err)
	}
	if votes, _ := repo.ListVotes(context.Background(), id); len(votes) != 0 {
		t.Errorf("stored %+v, want no vote", votes)
	}
}

func TestCastVote_CatalogError(t *testing.T) {
	down := vote.CatalogFunc(func(context.Context, string) (bool, error) {
		return false, fmt.Errorf("%w: foodji down", vote.ErrCatalogUnavailable)
	})
	svc := vote.NewService(memory.NewRepository(), down)

	_, err := svc.CastVote(context.Background(), mustSession(t, svc), "p1", 3)

	if !errors.Is(err, vote.ErrCatalogUnavailable) {
		t.Errorf("CastVote() error = %v, want ErrCatalogUnavailable", err)
	}
}

// Bad input is rejected without waiting on the network.
func TestCastVote_ValidatesBeforeCatalog(t *testing.T) {
	never := vote.CatalogFunc(func(context.Context, string) (bool, error) {
		t.Error("catalog called for invalid input")
		return true, nil
	})
	svc := vote.NewService(memory.NewRepository(), never)
	id := mustSession(t, svc)

	for _, c := range []struct {
		productID string
		score     int
	}{{"", 3}, {"p1", vote.MaxScore + 1}} {
		if _, err := svc.CastVote(context.Background(), id, c.productID, c.score); !errors.Is(err, vote.ErrInvalidInput) {
			t.Errorf("CastVote(%q, %d) error = %v, want ErrInvalidInput", c.productID, c.score, err)
		}
	}
}

func TestSessionVotes_OnlyOwnSession(t *testing.T) {
	svc := newService(t)
	mine, other := mustSession(t, svc), mustSession(t, svc)
	mustVote(t, svc, other, "p1", 5)

	votes, err := svc.SessionVotes(context.Background(), mine)

	if err != nil || len(votes) != 0 {
		t.Errorf("SessionVotes(mine) = %+v, %v; want no votes", votes, err)
	}
}

func TestSessionVotes_SortedByProduct(t *testing.T) {
	svc := newService(t)
	id := mustSession(t, svc)
	mustVote(t, svc, id, "b", 1)
	mustVote(t, svc, id, "a", 2)

	votes, err := svc.SessionVotes(context.Background(), id)
	if err != nil {
		t.Fatalf("SessionVotes() error = %v", err)
	}

	if len(votes) != 2 || votes[0].ProductID != "a" || votes[1].ProductID != "b" {
		t.Errorf("SessionVotes() = %+v, want products [a b]", votes)
	}
}

func TestProductScores_AveragesAndRounds(t *testing.T) {
	svc := newService(t)
	for _, score := range []int{5, 4, 4} {
		mustVote(t, svc, mustSession(t, svc), "p", score)
	}
	// A re-vote replaces the earlier vote, so it counts once.
	id := mustSession(t, svc)
	mustVote(t, svc, id, "q", 1)
	mustVote(t, svc, id, "q", 5)

	scores, err := svc.ProductScores(context.Background())
	if err != nil {
		t.Fatalf("ProductScores() error = %v", err)
	}

	want := []vote.ProductScore{
		{ProductID: "p", AverageScore: 4.33, VoteCount: 3},
		{ProductID: "q", AverageScore: 5, VoteCount: 1},
	}
	if len(scores) != len(want) {
		t.Fatalf("ProductScores() = %+v, want %+v", scores, want)
	}
	for i := range want {
		if scores[i] != want[i] {
			t.Errorf("ProductScores()[%d] = %+v, want %+v", i, scores[i], want[i])
		}
	}
}

func TestProductDetail_CountsAndAverage(t *testing.T) {
	svc := newService(t)
	for _, score := range []int{5, 4, 4} {
		mustVote(t, svc, mustSession(t, svc), "p", score)
	}
	// A re-vote moves the vote to the new score instead of adding one.
	id := mustSession(t, svc)
	mustVote(t, svc, id, "p", 1)
	mustVote(t, svc, id, "p", 5)
	mustVote(t, svc, id, "q", 3)

	d, err := svc.ProductDetail(context.Background(), "p")
	if err != nil {
		t.Fatalf("ProductDetail() error = %v", err)
	}

	if d.ProductID != "p" || d.VoteCount != 4 || d.AverageScore == nil || *d.AverageScore != 4.5 {
		t.Errorf("ProductDetail() = %+v, want p with 4 votes averaging 4.5", d)
	}
	if want := map[int]int{1: 0, 2: 0, 3: 0, 4: 2, 5: 2}; !maps.Equal(d.Distribution, want) {
		t.Errorf("Distribution = %v, want %v", d.Distribution, want)
	}
}

func TestProductDetail_Rounds(t *testing.T) {
	svc := newService(t)
	for _, score := range []int{5, 4, 4} {
		mustVote(t, svc, mustSession(t, svc), "p", score)
	}

	d, err := svc.ProductDetail(context.Background(), "p")

	if err != nil || d.AverageScore == nil || *d.AverageScore != 4.33 {
		t.Errorf("ProductDetail() = %+v, %v; want average 4.33", d, err)
	}
}

func TestProductDetail_NoVotes(t *testing.T) {
	svc := newService(t)

	d, err := svc.ProductDetail(context.Background(), "p")
	if err != nil {
		t.Fatalf("ProductDetail() error = %v", err)
	}

	if d.VoteCount != 0 || d.AverageScore != nil {
		t.Errorf("ProductDetail() = %+v, want 0 votes and no average", d)
	}
	if want := map[int]int{1: 0, 2: 0, 3: 0, 4: 0, 5: 0}; !maps.Equal(d.Distribution, want) {
		t.Errorf("Distribution = %v, want %v", d.Distribution, want)
	}
}

func TestProductDetail_Validation(t *testing.T) {
	svc := newService(t)

	for _, id := range []string{"", strings.Repeat("x", vote.MaxProductIDLength+1)} {
		if _, err := svc.ProductDetail(context.Background(), id); !errors.Is(err, vote.ErrInvalidInput) {
			t.Errorf("ProductDetail(%d-byte id) error = %v, want ErrInvalidInput", len(id), err)
		}
	}
}

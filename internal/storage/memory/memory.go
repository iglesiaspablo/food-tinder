// Package memory is an in-memory vote.Repository used by tests. It mirrors
// the behavior of the MongoDB repository without needing a database.
package memory

import (
	"cmp"
	"context"
	"slices"
	"sync"

	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

type Repository struct {
	mu       sync.Mutex
	sessions map[string]vote.Session
	votes    map[voteKey]vote.Vote
}

type voteKey struct{ sessionID, productID string }

func NewRepository() *Repository {
	return &Repository{
		sessions: make(map[string]vote.Session),
		votes:    make(map[voteKey]vote.Vote),
	}
}

func (r *Repository) CreateSession(_ context.Context, s vote.Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[s.ID] = s
	return nil
}

func (r *Repository) SessionExists(_ context.Context, id string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.sessions[id]
	return ok, nil
}

func (r *Repository) UpsertVote(_ context.Context, v vote.Vote) (vote.Vote, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := voteKey{v.SessionID, v.ProductID}
	if existing, ok := r.votes[key]; ok {
		v.CreatedAt = existing.CreatedAt
	}
	r.votes[key] = v
	return v, nil
}

func (r *Repository) ListVotes(_ context.Context, sessionID string) ([]vote.Vote, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	votes := make([]vote.Vote, 0)
	for _, v := range r.votes {
		if v.SessionID == sessionID {
			votes = append(votes, v)
		}
	}
	slices.SortFunc(votes, func(a, b vote.Vote) int { return cmp.Compare(a.ProductID, b.ProductID) })
	return votes, nil
}

func (r *Repository) AverageScores(_ context.Context) ([]vote.ProductScore, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sums := make(map[string]int)
	counts := make(map[string]int)
	for _, v := range r.votes {
		sums[v.ProductID] += v.Score
		counts[v.ProductID]++
	}
	scores := make([]vote.ProductScore, 0, len(counts))
	for id, n := range counts {
		scores = append(scores, vote.ProductScore{
			ProductID:    id,
			AverageScore: float64(sums[id]) / float64(n),
			VoteCount:    n,
		})
	}
	slices.SortFunc(scores, func(a, b vote.ProductScore) int { return cmp.Compare(a.ProductID, b.ProductID) })
	return scores, nil
}

func (r *Repository) ScoreCounts(_ context.Context, productID string) (map[int]int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	counts := make(map[int]int)
	for _, v := range r.votes {
		if v.ProductID == productID {
			counts[v.Score]++
		}
	}
	return counts, nil
}

func (r *Repository) Ping(context.Context) error { return nil }

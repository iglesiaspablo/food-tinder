package vote

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"time"
)

// 256 random bits: tokens can't be guessed.
const tokenBytes = 32

// Strict decoding accepts exactly one spelling of each token.
var tokenEncoding = base64.RawURLEncoding.Strict()

// Service validates all input before touching storage.
type Service struct {
	repo    Repository
	catalog Catalog
	now     func() time.Time
}

func NewService(repo Repository, catalog Catalog) *Service {
	return &Service{
		repo:    repo,
		catalog: catalog,
		// MongoDB keeps milliseconds; truncating makes returned times match stored ones.
		now: func() time.Time { return time.Now().UTC().Truncate(time.Millisecond) },
	}
}

// CreateSession returns the session's token. Only its hash is stored, so this
// is the only time the token is available.
func (s *Service) CreateSession(ctx context.Context) (Session, string, error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return Session{}, "", fmt.Errorf("generate token: %w", err)
	}
	session := Session{ID: hashToken(raw), CreatedAt: s.now()}
	if err := s.repo.CreateSession(ctx, session); err != nil {
		return Session{}, "", fmt.Errorf("create session: %w", err)
	}
	return session, tokenEncoding.EncodeToString(raw), nil
}

func (s *Service) Authenticate(ctx context.Context, token string) (string, error) {
	raw, err := tokenEncoding.DecodeString(token)
	if err != nil || len(raw) != tokenBytes {
		return "", ErrUnauthorized
	}
	id := hashToken(raw)
	ok, err := s.repo.SessionExists(ctx, id)
	if err != nil {
		return "", fmt.Errorf("check session: %w", err)
	}
	if !ok {
		return "", ErrUnauthorized
	}
	return id, nil
}

// CastVote trusts sessionID: it must come from Authenticate.
func (s *Service) CastVote(ctx context.Context, sessionID, productID string, score int) (Vote, error) {
	if err := validateProductID(productID); err != nil {
		return Vote{}, err
	}
	if score < MinScore || score > MaxScore {
		return Vote{}, fmt.Errorf("%w: score must be between %d and %d", ErrInvalidInput, MinScore, MaxScore)
	}
	// Checked last: it may call Foodji, and bad input shouldn't cost that.
	ok, err := s.catalog.HasProduct(ctx, productID)
	if err != nil {
		return Vote{}, fmt.Errorf("check product: %w", err)
	}
	if !ok {
		return Vote{}, ErrUnknownProduct
	}

	now := s.now()
	v, err := s.repo.UpsertVote(ctx, Vote{
		SessionID: sessionID,
		ProductID: productID,
		Score:     score,
		CreatedAt: now,
		UpdatedAt: now,
	})
	if err != nil {
		return Vote{}, fmt.Errorf("upsert vote: %w", err)
	}
	return v, nil
}

// SessionVotes trusts sessionID: it must come from Authenticate.
func (s *Service) SessionVotes(ctx context.Context, sessionID string) ([]Vote, error) {
	votes, err := s.repo.ListVotes(ctx, sessionID)
	if err != nil {
		return nil, fmt.Errorf("list votes: %w", err)
	}
	return votes, nil
}

// ProductScores rounds averages to two decimals.
func (s *Service) ProductScores(ctx context.Context) ([]ProductScore, error) {
	scores, err := s.repo.AverageScores(ctx)
	if err != nil {
		return nil, fmt.Errorf("average scores: %w", err)
	}
	for i := range scores {
		scores[i].AverageScore = math.Round(scores[i].AverageScore*100) / 100
	}
	return scores, nil
}

func (s *Service) ProductDetail(ctx context.Context, productID string) (ProductDetail, error) {
	if err := validateProductID(productID); err != nil {
		return ProductDetail{}, err
	}
	counts, err := s.repo.ScoreCounts(ctx, productID)
	if err != nil {
		return ProductDetail{}, fmt.Errorf("score counts: %w", err)
	}

	d := ProductDetail{ProductID: productID, Distribution: make(map[int]int, MaxScore-MinScore+1)}
	sum := 0
	for score := MinScore; score <= MaxScore; score++ {
		n := counts[score]
		d.Distribution[score] = n
		d.VoteCount += n
		sum += score * n
	}
	if d.VoteCount > 0 {
		avg := math.Round(float64(sum)/float64(d.VoteCount)*100) / 100
		d.AverageScore = &avg
	}
	return d, nil
}

func (s *Service) Ping(ctx context.Context) error {
	return s.repo.Ping(ctx)
}

func validateProductID(id string) error {
	if id == "" || len(id) > MaxProductIDLength {
		return fmt.Errorf("%w: product id must be 1 to %d characters", ErrInvalidInput, MaxProductIDLength)
	}
	return nil
}

// Plain SHA-256 (no salt or slow hash) is enough: 256 random bits can't be
// brute-forced.
func hashToken(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

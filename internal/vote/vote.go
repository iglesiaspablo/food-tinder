// Package vote holds the domain and the Repository contract. It knows nothing
// about HTTP or MongoDB.
package vote

import (
	"context"
	"errors"
	"time"
)

const (
	MinScore           = 1
	MaxScore           = 5
	MaxProductIDLength = 128
)

var (
	ErrInvalidInput = errors.New("invalid input")
	// ErrUnauthorized covers a missing, malformed or unknown token alike, so
	// callers can't tell which one it was.
	ErrUnauthorized = errors.New("unauthorized")
	// ErrUnknownProduct means the product is not on the Foodji machine.
	ErrUnknownProduct = errors.New("unknown product")
	// ErrCatalogUnavailable means the product list could not be loaded, so
	// no product can be checked.
	ErrCatalogUnavailable = errors.New("product catalog unavailable")
)

// Session.ID is the SHA-256 of the session's token; the token itself is never
// stored.
type Session struct {
	ID        string
	CreatedAt time.Time
}

// Vote is unique per (SessionID, ProductID); voting again replaces the score.
type Vote struct {
	SessionID string
	ProductID string
	Score     int
	CreatedAt time.Time
	UpdatedAt time.Time
}

type ProductScore struct {
	ProductID    string
	AverageScore float64
	VoteCount    int
}

type ProductDetail struct {
	ProductID string
	// AverageScore is nil when the product has no votes.
	AverageScore *float64
	VoteCount    int
	// Distribution has an entry for every score, zero if nobody gave it.
	Distribution map[int]int
}

// Repository implementations must be safe for concurrent use.
type Repository interface {
	CreateSession(ctx context.Context, s Session) error
	SessionExists(ctx context.Context, id string) (bool, error)
	// UpsertVote sets CreatedAt only on insert and returns the stored vote.
	UpsertVote(ctx context.Context, v Vote) (Vote, error)
	// ListVotes returns a session's votes sorted by ProductID.
	ListVotes(ctx context.Context, sessionID string) ([]Vote, error)
	// AverageScores returns unrounded averages sorted by ProductID.
	AverageScores(ctx context.Context) ([]ProductScore, error)
	// ScoreCounts maps each score given to productID to its number of votes.
	ScoreCounts(ctx context.Context, productID string) (map[int]int, error)
	Ping(ctx context.Context) error
}

// Catalog tells which products can be voted on. Implementations must be safe
// for concurrent use.
type Catalog interface {
	HasProduct(ctx context.Context, productID string) (bool, error)
}

// CatalogFunc adapts a function to Catalog.
type CatalogFunc func(ctx context.Context, productID string) (bool, error)

func (f CatalogFunc) HasProduct(ctx context.Context, productID string) (bool, error) {
	return f(ctx, productID)
}

// Package mongo implements vote.Repository on MongoDB. It works the same
// against a local MongoDB and MongoDB Atlas; only the connection string differs.
package mongo

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	mongodrv "go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"

	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

const (
	sessionsCollection = "sessions"
	votesCollection    = "votes"
)

// Connect creates a client; an unreachable server fails later calls, not this
// one. The pool is small: Atlas M0 allows 500 connections across all Lambdas.
func Connect(uri string) (*mongodrv.Client, error) {
	opts := options.Client().
		ApplyURI(uri).
		SetMaxPoolSize(5).
		SetServerSelectionTimeout(5 * time.Second)
	client, err := mongodrv.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("mongo connect: %w", err)
	}
	return client, nil
}

type Repository struct {
	db      *mongodrv.Database
	timeout time.Duration

	mu             sync.Mutex
	indexesEnsured bool
}

// NewRepository doesn't touch the database; see EnsureIndexes.
func NewRepository(db *mongodrv.Database, timeout time.Duration) *Repository {
	return &Repository{db: db, timeout: timeout}
}

// EnsureIndexes creates the indexes if missing. UpsertVote retries it until it
// succeeds once, so a database down at startup still gets them.
func (r *Repository) EnsureIndexes(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	return r.ensureIndexes(ctx)
}

func (r *Repository) ensureIndexes(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.indexesEnsured {
		return nil
	}
	// Creating indexes that already exist is a no-op.
	_, err := r.votes().Indexes().CreateMany(ctx, []mongodrv.IndexModel{
		// One vote per session and product. Also serves ListVotes lookups.
		{Keys: bson.D{{Key: "sessionId", Value: 1}, {Key: "productId", Value: 1}}, Options: options.Index().SetUnique(true)},
		// Supports the per-product aggregation.
		{Keys: bson.D{{Key: "productId", Value: 1}}},
	})
	if err != nil {
		return fmt.Errorf("create indexes: %w", err)
	}
	r.indexesEnsured = true
	return nil
}

type sessionDoc struct {
	ID        string    `bson:"_id"`
	CreatedAt time.Time `bson:"createdAt"`
}

type voteDoc struct {
	SessionID string    `bson:"sessionId"`
	ProductID string    `bson:"productId"`
	Score     int       `bson:"score"`
	CreatedAt time.Time `bson:"createdAt"`
	UpdatedAt time.Time `bson:"updatedAt"`
}

func (d voteDoc) toVote() vote.Vote {
	return vote.Vote{
		SessionID: d.SessionID,
		ProductID: d.ProductID,
		Score:     d.Score,
		CreatedAt: d.CreatedAt.UTC(),
		UpdatedAt: d.UpdatedAt.UTC(),
	}
}

func (r *Repository) sessions() *mongodrv.Collection { return r.db.Collection(sessionsCollection) }
func (r *Repository) votes() *mongodrv.Collection    { return r.db.Collection(votesCollection) }

func (r *Repository) CreateSession(ctx context.Context, s vote.Session) error {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	_, err := r.sessions().InsertOne(ctx, sessionDoc{ID: s.ID, CreatedAt: s.CreatedAt})
	return err
}

func (r *Repository) SessionExists(ctx context.Context, id string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	err := r.sessions().FindOne(ctx, bson.D{{Key: "_id", Value: id}}).Err()
	if errors.Is(err, mongodrv.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}

func (r *Repository) UpsertVote(ctx context.Context, v vote.Vote) (vote.Vote, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	// Without the unique index, concurrent first votes could store duplicates.
	if err := r.ensureIndexes(ctx); err != nil {
		return vote.Vote{}, err
	}
	got, err := r.upsertVote(ctx, v)
	// Concurrent first upserts of a pair can collide on the unique index;
	// retrying once takes the update path.
	if mongodrv.IsDuplicateKeyError(err) {
		got, err = r.upsertVote(ctx, v)
	}
	return got, err
}

func (r *Repository) upsertVote(ctx context.Context, v vote.Vote) (vote.Vote, error) {
	filter := bson.D{{Key: "sessionId", Value: v.SessionID}, {Key: "productId", Value: v.ProductID}}
	update := bson.D{
		{Key: "$set", Value: bson.D{{Key: "score", Value: v.Score}, {Key: "updatedAt", Value: v.UpdatedAt}}},
		{Key: "$setOnInsert", Value: bson.D{{Key: "createdAt", Value: v.CreatedAt}}},
	}
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)

	var doc voteDoc
	if err := r.votes().FindOneAndUpdate(ctx, filter, update, opts).Decode(&doc); err != nil {
		return vote.Vote{}, err
	}
	return doc.toVote(), nil
}

func (r *Repository) ListVotes(ctx context.Context, sessionID string) ([]vote.Vote, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	opts := options.Find().SetSort(bson.D{{Key: "productId", Value: 1}})
	cur, err := r.votes().Find(ctx, bson.D{{Key: "sessionId", Value: sessionID}}, opts)
	if err != nil {
		return nil, err
	}
	var docs []voteDoc
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	votes := make([]vote.Vote, 0, len(docs))
	for _, d := range docs {
		votes = append(votes, d.toVote())
	}
	return votes, nil
}

func (r *Repository) AverageScores(ctx context.Context) ([]vote.ProductScore, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	pipeline := mongodrv.Pipeline{
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$productId"},
			{Key: "averageScore", Value: bson.D{{Key: "$avg", Value: "$score"}}},
			{Key: "voteCount", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
		{{Key: "$sort", Value: bson.D{{Key: "_id", Value: 1}}}},
	}
	cur, err := r.votes().Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ProductID    string  `bson:"_id"`
		AverageScore float64 `bson:"averageScore"`
		VoteCount    int     `bson:"voteCount"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	scores := make([]vote.ProductScore, 0, len(rows))
	for _, row := range rows {
		scores = append(scores, vote.ProductScore(row))
	}
	return scores, nil
}

func (r *Repository) ScoreCounts(ctx context.Context, productID string) (map[int]int, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	pipeline := mongodrv.Pipeline{
		{{Key: "$match", Value: bson.D{{Key: "productId", Value: productID}}}},
		{{Key: "$group", Value: bson.D{
			{Key: "_id", Value: "$score"},
			{Key: "count", Value: bson.D{{Key: "$sum", Value: 1}}},
		}}},
	}
	cur, err := r.votes().Aggregate(ctx, pipeline)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		Score int `bson:"_id"`
		Count int `bson:"count"`
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	counts := make(map[int]int, len(rows))
	for _, row := range rows {
		counts[row.Score] = row.Count
	}
	return counts, nil
}

func (r *Repository) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	return r.db.Client().Ping(ctx, readpref.Primary())
}

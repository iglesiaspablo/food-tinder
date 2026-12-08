// Package app wires configuration, storage, service and HTTP API together.
// Both entrypoints (cmd/api and cmd/lambda) build the API through New.
package app

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/iglesiaspablo/food-tinder/internal/config"
	"github.com/iglesiaspablo/food-tinder/internal/foodji"
	"github.com/iglesiaspablo/food-tinder/internal/httpapi"
	storagemongo "github.com/iglesiaspablo/food-tinder/internal/storage/mongo"
	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

// New connects to MongoDB and builds the API handler; close disconnects it.
// Only a bad URI is an error: an unreachable database just makes /health 503.
func New(ctx context.Context, cfg config.Config, logger *slog.Logger) (http.Handler, func(context.Context) error, error) {
	client, err := storagemongo.Connect(cfg.MongoURI)
	if err != nil {
		return nil, nil, err
	}
	repo := storagemongo.NewRepository(client.Database(cfg.MongoDatabase), cfg.DBTimeout)
	if err := repo.EnsureIndexes(ctx); err != nil {
		logger.WarnContext(ctx, "database not ready at startup; indexes will be created on the first vote", "error", err)
	}
	catalog := foodji.NewCatalog(cfg.FoodjiMachineURL, cfg.CatalogTTL, logger)
	return httpapi.NewHandler(vote.NewService(repo, catalog), logger), client.Disconnect, nil
}

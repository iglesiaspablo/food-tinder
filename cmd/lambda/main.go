// Command lambda serves the food Tinder API on AWS Lambda behind an
// API Gateway HTTP API (payload format 2.0).
package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-lambda-go/lambda"
	"github.com/awslabs/aws-lambda-go-api-proxy/httpadapter"

	"github.com/iglesiaspablo/food-tinder/internal/app"
	"github.com/iglesiaspablo/food-tinder/internal/config"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	// Set up once per cold start so warm invocations reuse the Mongo pool. The
	// client is never closed: Lambda discards the frozen process.
	cfg, err := config.Load()
	if err != nil {
		logger.Error("load config", "error", err)
		os.Exit(1)
	}
	handler, _, err := app.New(context.Background(), cfg, logger)
	if err != nil {
		logger.Error("init app", "error", err)
		os.Exit(1)
	}

	lambda.Start(newProxy(handler))
}

// newProxy adapts handler to API Gateway HTTP API events. It re-encodes the
// path API Gateway decodes, so an id like a%23b isn't cut at the "#".
func newProxy(handler http.Handler) func(context.Context, events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
	adapter := httpadapter.NewV2(handler)
	return func(ctx context.Context, event events.APIGatewayV2HTTPRequest) (events.APIGatewayV2HTTPResponse, error) {
		event.RawPath = (&url.URL{Path: event.RawPath}).EscapedPath()
		return adapter.ProxyWithContext(ctx, event)
	}
}

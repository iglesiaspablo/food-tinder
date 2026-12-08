package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/aws/aws-lambda-go/events"
)

// API Gateway HTTP APIs pass the path to Lambda already percent-decoded, so a
// product id like "a#b" (sent as a%23b) must not be cut at the "#".
func TestProxy_DecodedPathCharacters(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /votes/{productId}", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.PathValue("productId")))
	})
	proxy := newProxy(mux)

	for _, id := range []string{"a#b", "a b", "café"} {
		event := events.APIGatewayV2HTTPRequest{RawPath: "/votes/" + id}
		event.RequestContext.HTTP.Method = http.MethodPut
		resp, err := proxy(context.Background(), event)
		if err != nil || resp.StatusCode != http.StatusOK || resp.Body != id {
			t.Errorf("product id %q: status %d, body %q, err %v", id, resp.StatusCode, resp.Body, err)
		}
	}
}

// Package httpapi exposes the vote service as a JSON REST API, served by the
// local server and, through an adapter, by AWS Lambda.
package httpapi

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

func NewHandler(svc *vote.Service, logger *slog.Logger) http.Handler {
	h := &handler{svc: svc, logger: logger}

	// Go 1.22+ patterns: method and path wildcards. The mux answers unknown
	// paths with 404 and wrong methods with 405 on its own.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /sessions", h.createSession)
	mux.HandleFunc("PUT /votes/{productId}", h.authenticated(h.castVote))
	mux.HandleFunc("GET /votes", h.authenticated(h.sessionVotes))
	mux.HandleFunc("GET /products/scores", h.productScores)
	mux.HandleFunc("GET /products/{productId}/score", h.productDetail)
	mux.HandleFunc("GET /health", h.health)
	// CORS preflights. The $default route sends them to Lambda too, so answer
	// them here; API Gateway adds the CORS headers from the stack's config.
	mux.HandleFunc("OPTIONS /", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})

	// Outermost first: the request id is set before logging reads it, and
	// recover sits inside logging so a panic is still logged as a 500.
	return withRequestID(withLogging(logger, withRecover(logger, mux)))
}

type handler struct {
	svc    *vote.Service
	logger *slog.Logger
}

type (
	sessionResponse struct {
		Token     string    `json:"token"`
		CreatedAt time.Time `json:"createdAt"`
	}
	voteResponse struct {
		ProductID string    `json:"productId"`
		Score     int       `json:"score"`
		CreatedAt time.Time `json:"createdAt"`
		UpdatedAt time.Time `json:"updatedAt"`
	}
	sessionVotesResponse struct {
		Votes []sessionVoteItem `json:"votes"`
	}
	sessionVoteItem struct {
		ProductID string    `json:"productId"`
		Score     int       `json:"score"`
		UpdatedAt time.Time `json:"updatedAt"`
	}
	productScoresResponse struct {
		Scores []productScoreItem `json:"scores"`
	}
	productScoreItem struct {
		ProductID    string  `json:"productId"`
		AverageScore float64 `json:"averageScore"`
		VoteCount    int     `json:"voteCount"`
	}
	productDetailResponse struct {
		ProductID    string      `json:"productId"`
		AverageScore *float64    `json:"averageScore"`
		VoteCount    int         `json:"voteCount"`
		Distribution map[int]int `json:"distribution"`
	}
)

// castVoteRequest is the body of PUT /votes/{productId}. Score is a pointer
// so a missing or null score can be told apart from an invalid one.
type castVoteRequest struct {
	Score *int `json:"score"`
}

func (h *handler) createSession(w http.ResponseWriter, r *http.Request) {
	s, token, err := h.svc.CreateSession(r.Context())
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	// The body is a credential: keep it out of browser and proxy caches.
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, sessionResponse{Token: token, CreatedAt: s.CreatedAt})
}

func (h *handler) castVote(w http.ResponseWriter, r *http.Request, sessionID string) {
	var req castVoteRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
		return
	}
	if req.Score == nil {
		writeError(w, http.StatusBadRequest, codeInvalidRequest, "score is required")
		return
	}

	v, err := h.svc.CastVote(r.Context(), sessionID, r.PathValue("productId"), *req.Score)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, voteResponse{
		ProductID: v.ProductID,
		Score:     v.Score,
		CreatedAt: v.CreatedAt,
		UpdatedAt: v.UpdatedAt,
	})
}

func (h *handler) sessionVotes(w http.ResponseWriter, r *http.Request, sessionID string) {
	votes, err := h.svc.SessionVotes(r.Context(), sessionID)
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	// make, not a nil slice, so an empty result encodes as [] rather than null.
	items := make([]sessionVoteItem, 0, len(votes))
	for _, v := range votes {
		items = append(items, sessionVoteItem{ProductID: v.ProductID, Score: v.Score, UpdatedAt: v.UpdatedAt})
	}
	writeJSON(w, http.StatusOK, sessionVotesResponse{Votes: items})
}

// authenticated runs next with the session id from the bearer token, or
// answers 401 before the request body is read.
func (h *handler) authenticated(next func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sessionID, err := h.svc.Authenticate(r.Context(), bearerToken(r))
		if err != nil {
			h.writeServiceError(w, r, err)
			return
		}
		next(w, r, sessionID)
	}
}

// bearerToken returns the token of an "Authorization: Bearer <token>" header,
// or "" if there is none. The scheme is case-insensitive (RFC 9110 §11.1).
func bearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return token
}

func (h *handler) productScores(w http.ResponseWriter, r *http.Request) {
	scores, err := h.svc.ProductScores(r.Context())
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	items := make([]productScoreItem, 0, len(scores))
	for _, s := range scores {
		items = append(items, productScoreItem(s))
	}
	writeJSON(w, http.StatusOK, productScoresResponse{Scores: items})
}

func (h *handler) productDetail(w http.ResponseWriter, r *http.Request) {
	d, err := h.svc.ProductDetail(r.Context(), r.PathValue("productId"))
	if err != nil {
		h.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, productDetailResponse(d))
}

func (h *handler) health(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Ping(r.Context()); err != nil {
		h.logger.ErrorContext(r.Context(), "health check failed", "requestId", requestIDFrom(r.Context()), "error", err)
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "database unreachable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// Unexpected errors are logged and hidden from the client.
func (h *handler) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, vote.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, codeInvalidRequest, err.Error())
	case errors.Is(err, vote.ErrUnauthorized):
		// RFC 9110 §11.6.1: a 401 must say how to authenticate.
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "a valid session token is required")
	case errors.Is(err, vote.ErrUnknownProduct):
		writeError(w, http.StatusNotFound, codeUnknownProduct, "product is not on the machine")
	case errors.Is(err, vote.ErrCatalogUnavailable):
		h.logger.ErrorContext(r.Context(), "request failed", "requestId", requestIDFrom(r.Context()), "error", err)
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "product catalog unavailable")
	default:
		h.logger.ErrorContext(r.Context(), "request failed", "requestId", requestIDFrom(r.Context()), "error", err)
		writeError(w, http.StatusInternalServerError, codeInternal, "internal server error")
	}
}

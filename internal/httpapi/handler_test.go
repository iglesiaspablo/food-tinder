package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/iglesiaspablo/food-tinder/internal/storage/memory"
	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

var allowAll = vote.CatalogFunc(func(context.Context, string) (bool, error) { return true, nil })

// newTestHandler accepts every product id.
func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	return newHandlerWithCatalog(allowAll)
}

func newHandlerWithCatalog(c vote.Catalog) http.Handler {
	return NewHandler(vote.NewService(memory.NewRepository(), c), discardLogger())
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func do(t *testing.T, h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, r)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("invalid JSON response %q: %v", rec.Body.String(), err)
	}
	return v
}

type errorBody struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func assertError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Errorf("status = %d, want %d (body %s)", rec.Code, status, rec.Body.String())
	}
	if got := decode[errorBody](t, rec).Error.Code; got != code {
		t.Errorf("error.code = %q, want %q", got, code)
	}
}

func createSession(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := do(t, h, http.MethodPost, "/sessions", "", "")
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /sessions status = %d, body %s", rec.Code, rec.Body.String())
	}
	return decode[sessionResponse](t, rec).Token
}

func TestCreateSession(t *testing.T) {
	h := newTestHandler(t)

	rec := do(t, h, http.MethodPost, "/sessions", "", "")

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	// The token is a credential: no cache or proxy may keep a copy.
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	body := decode[sessionResponse](t, rec)
	if body.Token == "" || body.CreatedAt.IsZero() {
		t.Errorf("body = %s, want a token and createdAt", rec.Body.String())
	}
}

func TestVoteFlow(t *testing.T) {
	h := newTestHandler(t)
	token := createSession(t, h)

	rec := do(t, h, http.MethodPut, "/votes/p1", token, `{"score":4}`)
	if rec.Code != http.StatusOK || decode[voteResponse](t, rec).Score != 4 {
		t.Fatalf("first vote: status %d, body %s", rec.Code, rec.Body.String())
	}
	rec = do(t, h, http.MethodPut, "/votes/p1", token, `{"score":2}`)
	got := decode[voteResponse](t, rec)
	if rec.Code != http.StatusOK || got.Score != 2 || got.ProductID != "p1" {
		t.Fatalf("re-vote: status %d, body %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, http.MethodGet, "/votes", token, "")
	votes := decode[sessionVotesResponse](t, rec)
	if rec.Code != http.StatusOK || len(votes.Votes) != 1 ||
		votes.Votes[0].ProductID != "p1" || votes.Votes[0].Score != 2 {
		t.Errorf("GET votes: status %d, body %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, http.MethodGet, "/products/scores", "", "")
	scores := decode[productScoresResponse](t, rec)
	want := productScoreItem{ProductID: "p1", AverageScore: 2, VoteCount: 1}
	if rec.Code != http.StatusOK || len(scores.Scores) != 1 || scores.Scores[0] != want {
		t.Errorf("GET scores: status %d, body %s", rec.Code, rec.Body.String())
	}
}

// Only POST /sessions hands out the token; no other response repeats it or
// the session id derived from it.
func TestResponsesDoNotEchoSession(t *testing.T) {
	h := newTestHandler(t)
	token := createSession(t, h)

	for _, rec := range []*httptest.ResponseRecorder{
		do(t, h, http.MethodPut, "/votes/p1", token, `{"score":4}`),
		do(t, h, http.MethodGet, "/votes", token, ""),
	} {
		body := rec.Body.String()
		if rec.Code != http.StatusOK || strings.Contains(body, token) || strings.Contains(body, "session") {
			t.Errorf("status %d, body %s: want 200 without the token or a session id", rec.Code, body)
		}
	}
}

func TestSessionVotes_EmptyIsArray(t *testing.T) {
	h := newTestHandler(t)
	token := createSession(t, h)

	rec := do(t, h, http.MethodGet, "/votes", token, "")

	if !strings.Contains(rec.Body.String(), `"votes":[]`) {
		t.Errorf("body = %s, want an empty votes array", rec.Body.String())
	}
}

func TestSessionVotes_OnlyOwnSession(t *testing.T) {
	h := newTestHandler(t)
	mine, other := createSession(t, h), createSession(t, h)
	do(t, h, http.MethodPut, "/votes/p1", other, `{"score":5}`)

	rec := do(t, h, http.MethodGet, "/votes", mine, "")

	if !strings.Contains(rec.Body.String(), `"votes":[]`) {
		t.Errorf("body = %s, want none of the other session's votes", rec.Body.String())
	}
}

func TestProductScores_EmptyIsArray(t *testing.T) {
	h := newTestHandler(t)

	rec := do(t, h, http.MethodGet, "/products/scores", "", "")

	if !strings.Contains(rec.Body.String(), `"scores":[]`) {
		t.Errorf("body = %s, want an empty scores array", rec.Body.String())
	}
}

func TestProductDetail(t *testing.T) {
	h := newTestHandler(t)
	do(t, h, http.MethodPut, "/votes/p1", createSession(t, h), `{"score":4}`)
	do(t, h, http.MethodPut, "/votes/p1", createSession(t, h), `{"score":5}`)

	rec := do(t, h, http.MethodGet, "/products/p1/score", "", "")

	got := decode[productDetailResponse](t, rec)
	if rec.Code != http.StatusOK || got.ProductID != "p1" || got.VoteCount != 2 ||
		got.AverageScore == nil || *got.AverageScore != 4.5 {
		t.Errorf("status %d, body %s; want p1 with 2 votes averaging 4.5", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"distribution":{"1":0,"2":0,"3":0,"4":1,"5":1}`) {
		t.Errorf("body = %s, want a count for every score", rec.Body.String())
	}
}

func TestProductDetail_NoVotes(t *testing.T) {
	h := newTestHandler(t)

	rec := do(t, h, http.MethodGet, "/products/p1/score", "", "")

	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"averageScore":null`) ||
		!strings.Contains(body, `"voteCount":0`) ||
		!strings.Contains(body, `"distribution":{"1":0,"2":0,"3":0,"4":0,"5":0}`) {
		t.Errorf("status %d, body %s; want 200 with a null average and zero counts", rec.Code, body)
	}
}

func TestProductDetail_EncodedID(t *testing.T) {
	h := newTestHandler(t)
	do(t, h, http.MethodPut, "/votes/a%20b", createSession(t, h), `{"score":3}`)

	rec := do(t, h, http.MethodGet, "/products/a%20b/score", "", "")

	got := decode[productDetailResponse](t, rec)
	if rec.Code != http.StatusOK || got.ProductID != "a b" || got.VoteCount != 1 {
		t.Errorf("status %d, body %s; want product \"a b\" with 1 vote", rec.Code, rec.Body.String())
	}
}

func TestProductDetail_TooLong(t *testing.T) {
	h := newTestHandler(t)

	rec := do(t, h, http.MethodGet, "/products/"+strings.Repeat("x", vote.MaxProductIDLength+1)+"/score", "", "")

	assertError(t, rec, http.StatusBadRequest, "invalid_request")
}

func TestCastVote_BadBodies(t *testing.T) {
	h := newTestHandler(t)
	token := createSession(t, h)

	bodies := map[string]string{
		"empty":          "",
		"no score":       `{}`,
		"null score":     `{"score":null}`,
		"string score":   `{"score":"5"}`,
		"float score":    `{"score":3.5}`,
		"unknown field":  `{"score":4,"x":1}`,
		"trailing JSON":  `{"score":4}{"score":5}`,
		"score too high": `{"score":9}`,
		"score too low":  `{"score":0}`,
		"too large":      `{"score":4,"pad":"` + strings.Repeat("a", 2048) + `"}`,
		"not JSON":       `score=4`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			rec := do(t, h, http.MethodPut, "/votes/p1", token, body)
			assertError(t, rec, http.StatusBadRequest, "invalid_request")
		})
	}
}

func TestCastVote_ProductIDFromPath(t *testing.T) {
	h := newTestHandler(t)
	token := createSession(t, h)

	rec := do(t, h, http.MethodPut, "/votes/a%20b", token, `{"score":3}`)
	if rec.Code != http.StatusOK || decode[voteResponse](t, rec).ProductID != "a b" {
		t.Errorf("encoded product id: status %d, body %s", rec.Code, rec.Body.String())
	}

	rec = do(t, h, http.MethodPut, "/votes/"+strings.Repeat("x", vote.MaxProductIDLength+1), token, `{"score":3}`)
	assertError(t, rec, http.StatusBadRequest, "invalid_request")
}

func TestCastVote_UnknownProduct(t *testing.T) {
	h := newHandlerWithCatalog(vote.CatalogFunc(func(context.Context, string) (bool, error) { return false, nil }))

	rec := do(t, h, http.MethodPut, "/votes/p1", createSession(t, h), `{"score":3}`)

	assertError(t, rec, http.StatusNotFound, "unknown_product")
}

func TestCastVote_CatalogUnavailable(t *testing.T) {
	h := newHandlerWithCatalog(vote.CatalogFunc(func(context.Context, string) (bool, error) {
		return false, fmt.Errorf("%w: foodji: secret detail", vote.ErrCatalogUnavailable)
	}))

	rec := do(t, h, http.MethodPut, "/votes/p1", createSession(t, h), `{"score":3}`)

	assertError(t, rec, http.StatusServiceUnavailable, "unavailable")
	if strings.Contains(rec.Body.String(), "secret detail") {
		t.Errorf("response leaks internal error: %s", rec.Body.String())
	}
}

func TestUnauthorized(t *testing.T) {
	h := newTestHandler(t)
	token := createSession(t, h)

	headers := map[string]string{
		"missing":         "",
		"unknown token":   "Bearer " + strings.Repeat("A", len(token)),
		"malformed token": "Bearer not-a-token",
		"no scheme":       token,
		"other scheme":    "Basic " + token,
		"empty bearer":    "Bearer ",
	}
	for name, header := range headers {
		for _, req := range []struct{ method, path, body string }{
			{http.MethodPut, "/votes/p1", `{"score":3}`},
			// An invalid body must not reveal anything before authentication.
			{http.MethodPut, "/votes/p1", `{"score":9}`},
			{http.MethodGet, "/votes", ""},
		} {
			t.Run(name+" "+req.method+" "+req.body, func(t *testing.T) {
				r := httptest.NewRequest(req.method, req.path, strings.NewReader(req.body))
				if header != "" {
					r.Header.Set("Authorization", header)
				}
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)

				assertError(t, rec, http.StatusUnauthorized, "unauthorized")
				if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
					t.Errorf("WWW-Authenticate = %q, want Bearer", got)
				}
			})
		}
	}
}

// The scheme name is case-insensitive (RFC 9110 §11.1).
func TestBearerSchemeCaseInsensitive(t *testing.T) {
	h := newTestHandler(t)
	token := createSession(t, h)

	r := httptest.NewRequest(http.MethodGet, "/votes", nil)
	r.Header.Set("Authorization", "bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)

	if rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
}

func TestHealth(t *testing.T) {
	h := newTestHandler(t)

	rec := do(t, h, http.MethodGet, "/health", "", "")

	if rec.Code != http.StatusOK || decode[map[string]string](t, rec)["status"] != "ok" {
		t.Errorf("status %d, body %s", rec.Code, rec.Body.String())
	}
}

// failingRepo simulates an unreachable database: every call returns err.
type failingRepo struct{ err error }

func (f failingRepo) CreateSession(context.Context, vote.Session) error   { return f.err }
func (f failingRepo) SessionExists(context.Context, string) (bool, error) { return false, f.err }
func (f failingRepo) UpsertVote(context.Context, vote.Vote) (vote.Vote, error) {
	return vote.Vote{}, f.err
}
func (f failingRepo) ListVotes(context.Context, string) ([]vote.Vote, error) { return nil, f.err }
func (f failingRepo) AverageScores(context.Context) ([]vote.ProductScore, error) {
	return nil, f.err
}
func (f failingRepo) ScoreCounts(context.Context, string) (map[int]int, error) { return nil, f.err }
func (f failingRepo) Ping(context.Context) error                               { return f.err }

func TestErrors_DBFailure(t *testing.T) {
	repo := failingRepo{err: errors.New("mongo: secret detail")}
	h := NewHandler(vote.NewService(repo, allowAll), discardLogger())
	// Well-formed, so the request gets as far as the database.
	token := strings.Repeat("A", 43)

	cases := []struct {
		method, path, body string
		status             int
		code               string
	}{
		{http.MethodGet, "/health", "", http.StatusServiceUnavailable, "unavailable"},
		{http.MethodPost, "/sessions", "", http.StatusInternalServerError, "internal"},
		{http.MethodPut, "/votes/p1", `{"score":3}`, http.StatusInternalServerError, "internal"},
		{http.MethodGet, "/votes", "", http.StatusInternalServerError, "internal"},
		{http.MethodGet, "/products/scores", "", http.StatusInternalServerError, "internal"},
		{http.MethodGet, "/products/p1/score", "", http.StatusInternalServerError, "internal"},
	}
	for _, c := range cases {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			rec := do(t, h, c.method, c.path, token, c.body)
			assertError(t, rec, c.status, c.code)
			if strings.Contains(rec.Body.String(), "secret detail") {
				t.Errorf("response leaks internal error: %s", rec.Body.String())
			}
		})
	}
}

// Browsers send a preflight before every PUT with a JSON body. On AWS, API
// Gateway adds the CORS headers, but the request itself reaches this handler.
func TestPreflight(t *testing.T) {
	h := newTestHandler(t)

	for _, path := range []string{"/sessions", "/votes", "/votes/p1"} {
		if rec := do(t, h, http.MethodOptions, path, "", ""); rec.Code != http.StatusNoContent {
			t.Errorf("OPTIONS %s status = %d, want %d", path, rec.Code, http.StatusNoContent)
		}
	}
}

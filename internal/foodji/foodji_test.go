package foodji_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/iglesiaspablo/food-tinder/internal/foodji"
	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

const ttl = 15 * time.Minute

// machine is a fake Foodji machine endpoint whose answer tests can change.
type machine struct {
	mu     sync.Mutex
	status int
	body   string
	hits   int
}

func (m *machine) set(status int, body string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status, m.body = status, body
}

func (m *machine) hitCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hits
}

func (m *machine) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hits++
	w.WriteHeader(m.status)
	_, _ = io.WriteString(w, m.body)
}

func products(ids ...string) string {
	items := make([]string, len(ids))
	for i, id := range ids {
		items[i] = `{"id":"` + id + `","name":"x"}`
	}
	return `{"status":"success","data":{"id":"m","machineProducts":[` + strings.Join(items, ",") + `]}}`
}

// clock is a manual clock starting at an arbitrary instant.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func setup(t *testing.T, status int, body string) (*foodji.Catalog, *machine, *clock) {
	t.Helper()
	m := &machine{status: status, body: body}
	srv := httptest.NewServer(m)
	t.Cleanup(srv.Close)
	clk := &clock{t: time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)}
	c := foodji.NewCatalog(srv.URL, ttl, slog.New(slog.NewTextHandler(io.Discard, nil)))
	foodji.SetClock(c, clk.now)
	return c, m, clk
}

func has(t *testing.T, c *foodji.Catalog, id string) bool {
	t.Helper()
	ok, err := c.HasProduct(context.Background(), id)
	if err != nil {
		t.Fatalf("HasProduct(%q) error = %v", id, err)
	}
	return ok
}

func assertHits(t *testing.T, m *machine, want int) {
	t.Helper()
	if got := m.hitCount(); got != want {
		t.Errorf("Foodji was called %d times, want %d", got, want)
	}
}

func TestHasProduct_KnownAndUnknown(t *testing.T) {
	c, m, _ := setup(t, http.StatusOK, products("a", "b"))

	if !has(t, c, "a") {
		t.Error(`"a" is on the machine, got false`)
	}
	if has(t, c, "zzz") {
		t.Error(`"zzz" is not on the machine, got true`)
	}
	// The miss came right after a fetch, so it doesn't fetch again.
	assertHits(t, m, 1)
}

func TestHasProduct_CachesUntilTTL(t *testing.T) {
	c, m, clk := setup(t, http.StatusOK, products("a"))

	has(t, c, "a")
	has(t, c, "a")
	assertHits(t, m, 1)

	clk.advance(ttl)
	has(t, c, "a")
	assertHits(t, m, 2)
}

func TestHasProduct_MissRefetchesOncePerMinute(t *testing.T) {
	c, m, clk := setup(t, http.StatusOK, products("a"))
	has(t, c, "a")
	m.set(http.StatusOK, products("a", "c"))

	clk.advance(30 * time.Second)
	if has(t, c, "c") {
		t.Error(`"c" found before a refetch was allowed`)
	}
	assertHits(t, m, 1)

	clk.advance(31 * time.Second)
	if !has(t, c, "c") {
		t.Error(`"c" not found after the refetch`)
	}
	assertHits(t, m, 2)

	// Junk ids can't make it call Foodji more than once a minute.
	has(t, c, "zzz")
	clk.advance(30 * time.Second)
	has(t, c, "zzz")
	assertHits(t, m, 2)
}

func TestHasProduct_StaleOnFailure(t *testing.T) {
	c, m, clk := setup(t, http.StatusOK, products("a"))
	has(t, c, "a")
	m.set(http.StatusInternalServerError, "")

	clk.advance(ttl + time.Minute)
	if !has(t, c, "a") {
		t.Error(`"a" not found on the stale list after a failed refresh`)
	}
	if !has(t, c, "a") {
		t.Error(`"a" not found on the stale list on the second lookup`)
	}
	// One failed refresh; the second lookup waits for the next minute.
	assertHits(t, m, 2)
}

// A 200 with no products is a broken answer, not an empty machine: it must not
// replace a good list and turn every vote into unknown_product.
func TestHasProduct_EmptyListIsFailure(t *testing.T) {
	for name, body := range map[string]string{
		"empty list":     products(),
		"error envelope": `{"status":"error","data":null}`,
		"empty object":   `{}`,
	} {
		t.Run(name, func(t *testing.T) {
			c, _, _ := setup(t, http.StatusOK, body)
			if _, err := c.HasProduct(context.Background(), "a"); !errors.Is(err, vote.ErrCatalogUnavailable) {
				t.Errorf("never loaded: error = %v, want ErrCatalogUnavailable", err)
			}

			c, m, clk := setup(t, http.StatusOK, products("a"))
			has(t, c, "a")
			m.set(http.StatusOK, body)
			clk.advance(ttl)
			if !has(t, c, "a") {
				t.Error(`"a" not found: the empty answer replaced the good list`)
			}
		})
	}
}

func TestHasProduct_NeverLoaded(t *testing.T) {
	c, m, _ := setup(t, http.StatusInternalServerError, "")

	for range 2 {
		_, err := c.HasProduct(context.Background(), "a")
		if !errors.Is(err, vote.ErrCatalogUnavailable) {
			t.Errorf("error = %v, want ErrCatalogUnavailable", err)
		}
	}
	// Failing fast: the second lookup doesn't wait on Foodji again.
	assertHits(t, m, 1)
}

func TestHasProduct_BadResponses(t *testing.T) {
	bodies := map[string]string{
		"malformed JSON": `{"data":`,
		"too large":      `{"data":{"machineProducts":[{"id":"` + strings.Repeat("x", 5<<20) + `"}]}}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			c, _, _ := setup(t, http.StatusOK, body)
			_, err := c.HasProduct(context.Background(), "a")
			if !errors.Is(err, vote.ErrCatalogUnavailable) {
				t.Errorf("error = %v, want ErrCatalogUnavailable", err)
			}
		})
	}
}

// One caller giving up must not fail the shared fetch for everyone else.
func TestHasProduct_CanceledCallerStillLoads(t *testing.T) {
	c, _, _ := setup(t, http.StatusOK, products("a"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	ok, err := c.HasProduct(ctx, "a")
	if err != nil || !ok {
		t.Errorf("HasProduct with a canceled context = %v, %v; want true, nil", ok, err)
	}
}

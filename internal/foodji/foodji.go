// Package foodji implements vote.Catalog with the product list of a Foodji
// machine, so votes can only name products the web app actually shows.
package foodji

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/iglesiaspablo/food-tinder/internal/vote"
)

const (
	fetchTimeout = 5 * time.Second
	// minRefetch spaces out calls to Foodji: refreshes caused by unknown ids
	// or failures happen at most this often.
	minRefetch = time.Minute
	// The machine's response is ~150 KB, mostly product details.
	maxBodyBytes = 4 << 20
)

// Catalog caches the machine's product ids in memory. It refreshes lazily,
// during a lookup, never in the background: a Lambda is frozen between
// requests, so a timer wouldn't run anyway.
type Catalog struct {
	url    string
	ttl    time.Duration
	client *http.Client
	logger *slog.Logger
	now    func() time.Time

	// mu is held across the fetch, so concurrent lookups on a cold instance
	// share one call to Foodji.
	mu          sync.Mutex
	products    map[string]struct{} // nil until the first successful fetch
	fetchedAt   time.Time
	lastAttempt time.Time
}

func NewCatalog(machineURL string, ttl time.Duration, logger *slog.Logger) *Catalog {
	return &Catalog{
		url:    machineURL,
		ttl:    ttl,
		client: &http.Client{Timeout: fetchTimeout},
		logger: logger,
		now:    time.Now,
	}
}

// HasProduct refreshes the list when it is older than the TTL, and once more
// when productID is missing, in case Foodji just added it. If Foodji fails, the
// last list is used; with no list at all it returns vote.ErrCatalogUnavailable.
func (c *Catalog) HasProduct(ctx context.Context, productID string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.products == nil || c.now().Sub(c.fetchedAt) >= c.ttl {
		c.refresh(ctx)
	}
	if c.products == nil {
		return false, fmt.Errorf("%w: product list never loaded", vote.ErrCatalogUnavailable)
	}
	if _, ok := c.products[productID]; ok {
		return true, nil
	}
	c.refresh(ctx)
	_, ok := c.products[productID]
	return ok, nil
}

// refresh fetches the list unless the last attempt was too recent. On failure
// it keeps the previous list.
func (c *Catalog) refresh(ctx context.Context) {
	now := c.now()
	if !c.lastAttempt.IsZero() && now.Sub(c.lastAttempt) < minRefetch {
		return
	}
	c.lastAttempt = now
	// The result is shared by every waiting lookup, so one caller giving up
	// must not cancel it; the client timeout still bounds it.
	products, err := c.fetch(context.WithoutCancel(ctx))
	if err != nil {
		c.logger.WarnContext(ctx, "foodji product list refresh failed", "error", err, "haveList", c.products != nil)
		return
	}
	c.products, c.fetchedAt = products, now
}

func (c *Catalog) fetch(ctx context.Context) (map[string]struct{}, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("foodji: status %d", resp.StatusCode)
	}

	var body struct {
		Data struct {
			MachineProducts []struct {
				ID string `json:"id"`
			} `json:"machineProducts"`
		} `json:"data"`
	}
	// One byte over the cap tells a truncated body apart from a complete one.
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxBodyBytes {
		return nil, errors.New("foodji: response too large")
	}
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, fmt.Errorf("foodji: decode: %w", err)
	}
	// A machine always lists something; an empty answer is an error envelope
	// or a bad deploy, and must not replace a good list.
	if len(body.Data.MachineProducts) == 0 {
		return nil, errors.New("foodji: no products in response")
	}

	products := make(map[string]struct{}, len(body.Data.MachineProducts))
	for _, p := range body.Data.MachineProducts {
		products[p.ID] = struct{}{}
	}
	return products, nil
}

package foodji

import "time"

// Test-only: lets foodji_test control time without exposing it in the API.
func SetClock(c *Catalog, now func() time.Time) { c.now = now }

package vote

import "time"

// Test-only: lets vote_test control time without exposing it in the API.
func SetClock(s *Service, now func() time.Time) { s.now = now }

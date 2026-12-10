package nyali

import (
	"errors"
	"time"
)

const DefaultHandoverDelay = 10 * time.Second

// The network does not acknowledge handset closure in the supplied callback
// protocol. Keep an explicit, configurable grace interval after writing the closing response.
func ParseHandoverDelay(value string) (time.Duration, error) {
	if value == "" {
		return DefaultHandoverDelay, nil
	}
	delay, err := time.ParseDuration(value)
	if err != nil || delay < 5*time.Second || delay > 30*time.Second {
		return 0, errors.New("payment handover delay must be between 5s and 30s")
	}
	return delay, nil
}

// QueueDispatch records an explicit retry; it never creates another payment.
func (s *Store) QueueDispatch(ref string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.closed {
		return false, errors.New("journal unavailable")
	}
	r, ok := s.entries[ref]
	if !ok {
		return false, errors.New("payment missing")
	}
	if !r.Open() || r.Status == "Successful" || r.DispatchState == "claimed" {
		return false, nil
	}
	if r.DispatchState == "waiting_response" || r.DispatchState == "queued" {
		return true, nil
	}
	r.DispatchState, r.DispatchRetry = "waiting_response", true
	r.DispatchExpires = time.Now().Add(3 * time.Minute)
	s.entries[ref] = r
	if err := s.save(); err != nil {
		return false, err
	}
	return true, nil
}

// ReleaseDispatch is called only after the terminal HTTP response body is written.
// A short handover gap gives the mobile network time to close the USSD session.
func (s *Store) ReleaseDispatch(ref string, now time.Time, delay time.Duration) error {
	if delay < 5*time.Second || delay > 30*time.Second {
		return errors.New("invalid handover delay")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.closed {
		return errors.New("journal unavailable")
	}
	r, ok := s.entries[ref]
	if !ok {
		return errors.New("payment missing")
	}
	if r.DispatchState != "waiting_response" {
		return nil
	}
	r.DispatchState, r.DispatchAfter = "queued", now.Add(delay)
	s.entries[ref] = r
	return s.save()
}

// RecoverDispatch retains written-response, never-submitted requests across a restart.
// An unconfirmed closing response never launches a collection after recovery.
// Claimed operations might already have reached the provider: only reconciliation
// or a later explicit same-reference retry may resolve/resubmit those operations.
func (s *Store) RecoverDispatch(now time.Time, delay time.Duration) error {
	if delay < 5*time.Second || delay > 30*time.Second {
		return errors.New("invalid handover delay")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.closed {
		return errors.New("journal unavailable")
	}
	changed := false
	for ref, r := range s.entries {
		switch r.DispatchState {
		case "waiting_response":
			// No durable evidence of a completed closing response: do not launch.
			r.DispatchState = ""
			if !r.DispatchRetry && r.Status == "Submitting" && r.ProviderReference == "" {
				r.Status, r.ErrorCode = "Failed", "NOT_SUBMITTED_RESPONSE_UNCONFIRMED"
			}
		case "queued":
			if r.DispatchAfter.Before(now.Add(delay)) {
				r.DispatchAfter = now.Add(delay)
			}
		case "claimed":
			r.DispatchState = ""
		default:
			continue
		}
		s.entries[ref] = r
		changed = true
	}
	if changed {
		return s.save()
	}
	return nil
}

// ClaimDispatch commits the single dispatch before any provider call. A crash
// after this commit is an uncertain outcome, never an automatic resubmission.
func (s *Store) ClaimDispatch(now time.Time) (Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.closed {
		return Entry{}, false, errors.New("journal unavailable")
	}
	var selected Entry
	for _, r := range s.entries {
		if r.DispatchState != "queued" || now.Before(r.DispatchAfter) {
			continue
		}
		if selected.Ref == "" || r.Created.Before(selected.Created) {
			selected = r
		}
	}
	if selected.Ref == "" {
		return Entry{}, false, nil
	}
	if !selected.DispatchExpires.IsZero() && now.After(selected.DispatchExpires) {
		selected.DispatchState = ""
		if !selected.DispatchRetry && selected.Status == "Submitting" && selected.ProviderReference == "" {
			selected.Status, selected.ErrorCode = "Failed", "NOT_SUBMITTED_QUEUE_EXPIRED"
		}
		s.entries[selected.Ref] = selected
		return Entry{}, false, s.save()
	}
	if !selected.Open() || selected.Status == "Successful" {
		selected.DispatchState = ""
		s.entries[selected.Ref] = selected
		return Entry{}, false, s.save()
	}
	selected.DispatchState = "claimed"
	s.entries[selected.Ref] = selected
	if err := s.save(); err != nil {
		return Entry{}, false, err
	}
	return selected, true, nil
}
func (s *Store) CompleteDispatch(ref string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || s.closed {
		return errors.New("journal unavailable")
	}
	r, ok := s.entries[ref]
	if !ok {
		return errors.New("payment missing")
	}
	if r.DispatchState != "claimed" {
		return nil
	}
	r.DispatchState = ""
	s.entries[ref] = r
	return s.save()
}

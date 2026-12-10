package nyali

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"
)

func TestDispatchRecoveryNeverReplaysClaimedOperation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.enc")
	key := bytes.Repeat([]byte{3}, 32)
	s, err := OpenStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := s.Reserve(Entry{Ref: "USSD-fixture", LoanID: 42, DispatchState: "waiting_response"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if _, ok, err := s.ClaimDispatch(now.Add(time.Hour)); ok || err != nil {
		t.Fatal("unflushed callback dispatched", err)
	}
	s.Close()
	s, err = OpenStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.RecoverDispatch(now); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.ClaimDispatch(now.Add(time.Second)); ok || err != nil {
		t.Fatal("recovery skipped handover gap", err)
	}
	claimed, ok, err := s.ClaimDispatch(now.Add(3 * time.Second))
	if !ok || err != nil || claimed.Ref != r.Ref {
		t.Fatal(ok, err)
	}
	s.Close()
	s, err = OpenStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.RecoverDispatch(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, err = s.ClaimDispatch(now.Add(time.Hour)); ok || err != nil {
		t.Fatal("uncertain dispatched again after restart", err)
	}
	old, _ := s.Lookup(r.Ref)
	if queued, err := s.QueueDispatch(r.Ref); err != nil || !queued {
		t.Fatal(err)
	}
	old.Status = "Pending"
	if err = s.Update(old); err != nil {
		t.Fatal(err)
	}
	current, _ := s.Lookup(r.Ref)
	if current.DispatchState != "waiting_response" || !current.DispatchRetry {
		t.Fatal("stale status update erased retry", current)
	}
}

func TestExpiredDispatchDoesNotStartLateCharge(t *testing.T) {
	for _, retry := range []bool{false, true} {
		s, err := OpenStore(filepath.Join(t.TempDir(), "journal.enc"), bytes.Repeat([]byte{4}, 32))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		now := time.Now()
		r, _, err := s.Reserve(Entry{Ref: "USSD-expiry", LoanID: 42, DispatchState: "waiting_response", DispatchExpires: now.Add(time.Minute), DispatchRetry: retry})
		if err != nil {
			t.Fatal(err)
		}
		if retry {
			r.Status = "Pending"
			if err = s.Update(r); err != nil {
				t.Fatal(err)
			}
		}
		if err = s.ReleaseDispatch(r.Ref, now); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := s.ClaimDispatch(now.Add(4 * time.Minute)); ok || err != nil {
			t.Fatal("expired request dispatched", err)
		}
		r, _ = s.Lookup(r.Ref)
		want := "Failed"
		if retry {
			want = "Pending"
		}
		if r.Status != want || r.DispatchState != "" {
			t.Fatal(retry, r.Status, r.DispatchState)
		}
	}
}

package ussdgateway

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Mightyfin/mightyfin-ussd/internal/nyali"
)

func TestPaymentDispatchWaitsForTerminalResponseAndHandover(t *testing.T) {
	for _, otherBorrower := range []bool{false, true} {
		t.Run(map[bool]string{false: "own-loan", true: "on-behalf"}[otherBorrower], func(t *testing.T) {
			p, api, _, _ := newNyaliFixture(t)
			p.DeferCollections = true
			s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
			caller, menu := "0970000001", "1"
			if otherBorrower {
				caller, menu = "0970000003", "2"
			}
			steps := []struct{ input, kind string }{{"29", "1"}, {menu, "2"}}
			if otherBorrower {
				steps = append(steps, struct{ input, kind string }{"2", "2"}, struct{ input, kind string }{"0970000001", "2"})
			}
			for _, answer := range []string{"1", "1", "20", "2", "0970000002", "1"} {
				steps = append(steps, struct{ input, kind string }{answer, "2"})
			}
			for _, step := range steps {
				w := hobby(s, "deferred-payment", caller, step.input, step.kind)
				if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" {
					t.Fatal(step, w.Code, w.Body.String())
				}
			}
			started := time.Now()
			w := hobby(s, "deferred-payment", caller, "1", "2")
			if w.Code != 200 || w.Header().Get("FreeFlow") != "FB" || w.Flushed || !strings.Contains(w.Body.String(), "Please wait for the mobile-money prompt") || time.Since(started) > time.Second {
				t.Fatal("terminal response failed", w.Code, w.Flushed, w.Body.String())
			}
			if api.calls != 0 {
				t.Fatal("wallet prompt sent before closing USSD")
			}
			r := p.Store.Snapshot()[0]
			if r.DispatchState != "queued" || r.DispatchAfter.Before(started.Add(p.PaymentHandoverDelay())) || r.Payer != "260970000002" {
				t.Fatal(r.DispatchState, r.DispatchAfter, r.Payer)
			}
			p.dispatchNext(context.Background(), r.DispatchAfter.Add(-time.Millisecond))
			if api.calls != 0 {
				t.Fatal("handover gap ignored")
			}
			p.dispatchNext(context.Background(), r.DispatchAfter)
			if api.calls != 1 || api.lastPayer != "260970000002" {
				t.Fatal(api.calls, api.lastPayer)
			}
			p.dispatchNext(context.Background(), r.DispatchAfter.Add(time.Minute))
			w = hobby(s, "deferred-payment", caller, "1", "2")
			if api.calls != 1 || !strings.Contains(w.Body.String(), "Please wait for the mobile-money prompt") {
				t.Fatal("duplicate callback dispatched again")
			}
		})
	}
}

func TestDeferredRetryPreservesOriginalReferenceAndFinancialOutcome(t *testing.T) {
	for _, reject := range []bool{false, true} {
		p, api, _, _ := newNyaliFixture(t)
		p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", strings.Repeat("a", 64))
		p.DeferCollections = true
		hooks := &collectionResponseHooks{}
		ctx := context.WithValue(context.Background(), collectionResponseKey{}, hooks)
		status, err := p.CollectFor(ctx, "260970000003", "260970000001", "260970000002", 42, "20", strings.Repeat("a", 64))
		if err != nil || status != "retry_queued" || api.calls != 1 || len(hooks.release) != 1 {
			t.Fatal(status, err, api.calls)
		}
		if reject {
			api.err = &nyali.APIError{Status: 422, Uncertain: false}
		}
		hooks.release[0]()
		r := p.Store.Snapshot()[0]
		p.dispatchNext(context.Background(), r.DispatchAfter)
		if api.calls != 2 || api.collectRefs[0] != api.collectRefs[1] {
			t.Fatal(api.collectRefs)
		}
		r, _ = p.Store.Lookup(r.Ref)
		if r.Status != "Pending" || r.DispatchState != "" {
			t.Fatal("retry changed original outcome", r.Status, r.DispatchState)
		}
	}
}

func TestDeferredUncertainSubmissionIsNotAutomaticallyRepeated(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	p.DeferCollections = true
	hooks := &collectionResponseHooks{}
	ctx := context.WithValue(context.Background(), collectionResponseKey{}, hooks)
	status, err := p.CollectFor(ctx, "260970000003", "260970000001", "260970000002", 42, "20", strings.Repeat("a", 64))
	if err != nil || status != "queued" {
		t.Fatal(status, err)
	}
	hooks.release[0]()
	api.err = &nyali.APIError{Status: 0, Uncertain: true}
	r := p.Store.Snapshot()[0]
	p.dispatchNext(context.Background(), r.DispatchAfter)
	p.dispatchNext(context.Background(), r.DispatchAfter.Add(time.Minute))
	r, _ = p.Store.Lookup(r.Ref)
	if api.calls != 1 || r.Status != "Unknown" || r.DispatchState != "" {
		t.Fatal(api.calls, r.Status, r.DispatchState)
	}
}

func TestNewDeferredConfirmationIsNotBlockedByEarlierOutcome(t *testing.T) {
	for _, priorStatus := range []string{"Pending", "Unknown"} {
		for _, changePayer := range []bool{false, true} {
			p, api, _, _ := newNyaliFixture(t)
			api.status = priorStatus
			p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", strings.Repeat("a", 64))
			p.DeferCollections = true
			hooks := &collectionResponseHooks{}
			ctx := context.WithValue(context.Background(), collectionResponseKey{}, hooks)
			payer := "260970000002"
			if changePayer {
				payer = "260970000004"
			}
			status, err := p.CollectFor(ctx, "260970000003", "260970000001", payer, 42, "20", strings.Repeat("b", 64))
			if err != nil || status != "queued" || api.calls != 1 || len(hooks.release) != 1 || len(p.Store.Snapshot()) != 2 {
				t.Fatal(priorStatus, changePayer, status, err, api.calls)
			}
			hooks.release[0]()
			r, _ := p.Store.Lookup("USSD-" + strings.Repeat("b", 64))
			api.status = "Pending"
			p.dispatchNext(context.Background(), r.DispatchAfter)
			if api.calls != 2 || api.collectRefs[0] == api.collectRefs[1] || api.lastPayer != payer {
				t.Fatal("new payment did not reach provider", api.collectRefs, api.lastPayer)
			}
			old, _ := p.Store.Lookup("USSD-" + strings.Repeat("a", 64))
			if old.Status != priorStatus {
				t.Fatal("old outcome changed", old.Status)
			}
			p.dispatchNext(context.Background(), r.DispatchAfter.Add(time.Minute))
			if api.calls != 2 {
				t.Fatal("dispatcher repeated payment")
			}
		}
	}
}

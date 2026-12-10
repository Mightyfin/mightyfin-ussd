package ussdgateway

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Mightyfin/mightyfin-ussd/internal/nyali"
)

type collectionResponseKey struct{}
type collectionResponseHooks struct{ release []func() }

func (p *NyaliPayments) PaymentHandoverDelay() time.Duration {
	if p.HandoverDelay == 0 {
		return nyali.DefaultHandoverDelay
	}
	return p.HandoverDelay
}

func (p *NyaliPayments) deferCollection(ctx context.Context) bool {
	hooks, _ := ctx.Value(collectionResponseKey{}).(*collectionResponseHooks)
	return p.DeferCollections && hooks != nil
}
func (p *NyaliPayments) releaseAfterResponse(ctx context.Context, ref string) {
	hooks := ctx.Value(collectionResponseKey{}).(*collectionResponseHooks)
	hooks.release = append(hooks.release, func() {
		if err := p.Store.ReleaseDispatch(ref, time.Now(), p.PaymentHandoverDelay()); err != nil {
			log.Printf("Nyali payment dispatch release requires review")
		} else {
			log.Printf("Nyali handover scheduled: ref=%s delay_ms=%d", shortPaymentRef(ref), p.PaymentHandoverDelay().Milliseconds())
		}
	})
}

func shortPaymentRef(ref string) string {
	if len(ref) > 17 {
		return ref[:17]
	}
	return ref
}

func (p *NyaliPayments) dispatchNext(ctx context.Context, now time.Time) {
	if !p.Ready(ctx) {
		return
	}
	r, ok, err := p.Store.ClaimDispatch(now)
	if err != nil || !ok {
		return
	}
	log.Printf("Nyali payment dispatch started: ref=%s ready_since=%s", r.ShortRef(), r.DispatchAfter.UTC().Format(time.RFC3339Nano))
	callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	result, err := p.Client.Collect(callCtx, r.LoanID, r.Payer, r.Amount, r.Ref)
	cancel()
	if err != nil {
		if !r.DispatchRetry {
			r.Status, r.ErrorCode = "Unknown", "INITIATION_UNCONFIRMED"
			var api *nyali.APIError
			if errors.As(err, &api) && !api.Uncertain {
				r.Status, r.ErrorCode = "Failed", fmt.Sprintf("NOT_SUBMITTED_HTTP_%d", api.Status)
				if api.Status == 503 {
					p.disabledUntil.Store(time.Now().Add(time.Minute).Unix())
				}
			}
		}
	} else if r.ProviderReference != "" && r.ProviderReference != result.Reference {
		r.ErrorCode = "PROVIDER_DETAILS_MISMATCH"
	} else {
		r.Status, r.Posted, r.ProviderReference, r.ErrorCode = result.Status, result.Posted, result.Reference, ""
	}
	if err := p.Store.Update(r); err != nil {
		log.Printf("Nyali payment dispatch result persistence requires review")
		return
	}
	if err := p.Store.CompleteDispatch(r.Ref); err != nil {
		log.Printf("Nyali payment dispatch completion requires review")
		return
	}
	log.Printf("Nyali payment dispatch: ref=%s retry=%t status=%s", r.ShortRef(), r.DispatchRetry, r.Status)
}

// Only durable, explicitly confirmed commands are dispatched. Status polling and
// process recovery never automatically repeat an already-claimed provider call.
func (p *NyaliPayments) RunDispatch(ctx context.Context) {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			p.dispatchNext(ctx, now)
		}
	}
}

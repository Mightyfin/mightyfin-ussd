package ussdgateway

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Mightyfin/mightyfin-ussd/internal/nyali"
)

type nyaliMemoKey struct{}
type nyaliMemo struct {
	phone    string
	customer nyali.Customer
	err      error
	loaded   bool
}

func nyaliRequestContext(ctx context.Context) context.Context {
	return context.WithValue(ctx, nyaliMemoKey{}, &nyaliMemo{})
}

type NyaliAPI interface {
	Verify(context.Context, string) (nyali.VerifyResponse, error)
	Collect(context.Context, int64, string, string, string) (nyali.Collection, error)
	Payments(context.Context, string) (nyali.Payments, error)
}
type NyaliPayments struct {
	Client           NyaliAPI
	Store            *nyali.Store
	Notifier         ResultNotifier
	SMSFrom          time.Time
	DeferCollections bool
	Fallback         interface {
		Welcome(context.Context, string) (string, error)
	}
	disabledUntil atomic.Int64
}

var errNyaliNoMatch = errors.New("Nyali customer not found")

func (p *NyaliPayments) customer(ctx context.Context, phone string, fresh bool) (result nyali.Customer, resultErr error) {
	canonical, e := nyali.Phone(phone)
	if e != nil {
		return nyali.Customer{}, e
	}
	memo, _ := ctx.Value(nyaliMemoKey{}).(*nyaliMemo)
	if !fresh && memo != nil && memo.loaded && memo.phone == canonical {
		return memo.customer, memo.err
	}

	if memo != nil {
		defer func() {
			memo.loaded, memo.phone = true, canonical
			memo.customer, memo.err = result, resultErr
		}()
	}
	r, e := p.Client.Verify(ctx, canonical)
	if e != nil {
		return nyali.Customer{}, e
	}
	if len(r.Clients) == 0 {
		return nyali.Customer{}, errNyaliNoMatch
	}
	if len(r.Clients) != 1 || r.Clients[0].ID <= 0 {
		return nyali.Customer{}, errors.New("Nyali account needs assistance")
	}
	c := r.Clients[0]
	mobile, e := nyali.Phone(c.Mobile)
	if e != nil || mobile != canonical {
		return nyali.Customer{}, errors.New("Nyali caller ownership mismatch")
	}
	if memo != nil {
		memo.loaded = true
		memo.phone = canonical
		memo.customer = c
		memo.err = nil
	}
	return c, nil
}
func nyaliPayable(l nyali.Loan) (bool, error) {
	if l.Status != "disbursed" {
		return false, nil
	}
	n, e := nyali.Cents(l.Outstanding.Total.String())
	if e != nil {
		return false, e
	}
	return n > 0, nil
}
func (p *NyaliPayments) Welcome(ctx context.Context, phone string) (string, error) {
	c, e := p.customer(ctx, phone, false)
	if e == nil {
		if name := strings.Fields(c.Name); len(name) > 0 {
			return name[0], nil
		}
	}
	if p.Fallback != nil {
		return p.Fallback.Welcome(ctx, phone)
	}
	return "", e
}
func (p *NyaliPayments) HasPayable(ctx context.Context, phone string) (bool, error) {
	c, e := p.customer(ctx, phone, false)
	if errors.Is(e, errNyaliNoMatch) {
		return false, nil
	}
	if e != nil {
		return false, e
	}
	for _, l := range c.Loans {
		ok, e := nyaliPayable(l)
		if e != nil {
			return false, e
		}
		if ok {
			return true, nil
		}
	}
	return false, nil
}
func (p *NyaliPayments) Ready(context.Context) bool {
	return p.Store.Healthy() && time.Now().Unix() >= p.disabledUntil.Load()
}

type NyaliLookupError struct{ message string }

func (e *NyaliLookupError) Error() string        { return e.message }
func (e *NyaliLookupError) CustomerText() string { return e.message }
func (p *NyaliPayments) Loans(ctx context.Context, phone string, history bool) ([]PayLoan, error) {
	initiated := []PayLoan{}
	if history {
		seen := map[int64]bool{}
		for _, r := range p.Store.Snapshot() {
			if r.InitiatorHash == nyali.Caller(phone) && !seen[r.LoanID] {
				seen[r.LoanID] = true
				initiated = append(initiated, PayLoan{ID: r.LoanID})
			}
		}
	}
	c, e := p.customer(ctx, phone, false)
	// The caller can read their own initiated receipts without having a Nyali
	// borrower account. Do not lose other borrower-owned receipts when available.
	if history && e != nil && len(initiated) > 0 {
		return initiated, nil
	}
	if errors.Is(e, errNyaliNoMatch) {
		if history {
			for _, r := range p.Store.Snapshot() {
				if r.BorrowerHash == nyali.Caller(phone) {
					return nil, errors.New("Nyali account needs review")
				}
			}
		}
		return nil, &NyaliLookupError{"No loan account matches your registered number. Please get assistance."}
	}
	if e != nil {
		return nil, e
	}
	result := initiated
	if history {
		seen := map[int64]bool{}
		for _, loan := range initiated {
			seen[loan.ID] = true
		}
		for _, r := range p.Store.Snapshot() {
			if r.BorrowerHash == nyali.Caller(phone) && r.ClientID == c.ID && !seen[r.LoanID] {
				seen[r.LoanID] = true
				result = append(result, PayLoan{ID: r.LoanID})
			}
		}
	} else {
		for _, l := range c.Loans {
			ok, e := nyaliPayable(l)
			if e != nil {
				return nil, e
			}
			if !ok {
				continue
			}
			if l.ID <= 0 {
				return nil, errors.New("invalid Nyali loan")
			}
			total, _ := nyali.Amount(l.Outstanding.Total.String())
			item := PayLoan{ID: l.ID, Outstanding: total}
			// Provider schedule figures can predate repayments. Never advertise an
			// instalment larger than the current authoritative outstanding balance.
			// Fall back to the balance without inventing a revised instalment.
			totalCents, _ := nyali.Cents(total)
			if a, e := nyali.Amount(l.Outstanding.Arrears.String()); e == nil {
				if due, _ := nyali.Cents(a); due <= totalCents {
					item.Due, item.DueLabel = a, "Due"
				}
			} else if l.Next != nil {
				instalment := l.Next.TotalDue.String()
				// Nyali's remaining_due is the member's unpaid instalment;
				// total_due can still contain the original scheduled amount.
				// Explicit zero/invalid remaining_due must not revive total_due.
				if l.Next.RemainingDue.String() != "" {
					instalment = l.Next.RemainingDue.String()
				}
				if a, e := nyali.Amount(instalment); e == nil {
					if due, _ := nyali.Cents(a); due <= totalCents {
						item.Due, item.DueLabel = a, "Next"
					}
				}
			}
			result = append(result, item)
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].ID < result[j].ID })
	return result, nil
}
func nyaliStatus(r nyali.Entry) string {
	switch r.Status {
	case "Successful":
		if r.Posted {
			return "completed"
		}
		return "posting_pending"
	case "Failed":
		return "failed"
	case "Pending":
		return "pending"
	default:
		return "processing"
	}
}
func (p *NyaliPayments) Collect(ctx context.Context, phone string, id int64, amount, key string) (string, error) {
	return p.CollectFrom(ctx, phone, phone, id, amount, key)
}
func (p *NyaliPayments) CollectFrom(ctx context.Context, phone, payer string, id int64, amount, key string) (string, error) {
	return p.CollectFor(ctx, phone, phone, payer, id, amount, key)
}

func (p *NyaliPayments) SupportsBorrowerRepayment() bool { return true }

// CollectFor is a restricted repayment command: initiator is the trusted gateway
// caller, phone identifies the borrower, and payer receives provider authorization.
// This grants no account login, application, document or offer access.
func (p *NyaliPayments) CollectFor(ctx context.Context, initiator, phone, payer string, id int64, amount, key string) (string, error) {
	initiator, e := nyali.Phone(initiator)
	if e != nil {
		return "unavailable", nil
	}
	canonical, e := nyali.Phone(phone)
	if e != nil {
		return "unavailable", nil
	}
	payer, e = nyali.Phone(payer)
	if e != nil {
		return "unavailable", nil
	}
	a, e := nyali.Amount(amount)
	if e != nil || len(key) != 64 {
		return "unavailable", nil
	}
	// Reverify the selected borrower and current loan ownership/balance before any charge.
	c, e := p.customer(ctx, canonical, true)
	if e != nil {
		return "unavailable", nil
	}
	// A retry belongs to its original operation even after repayment closes the
	// loan. Revalidate the customer, then compare all immutable intent fields.
	if old, ok := p.Store.Lookup("USSD-" + key); ok {
		if old.BorrowerHash != nyali.Caller(canonical) || old.ClientID != c.ID || (old.InitiatorHash != "" && old.InitiatorHash != nyali.Caller(initiator)) || old.LoanID != id || old.Payer != payer || old.Amount != a {
			return "unavailable", nil
		}
		if old.Open() {
			return p.retryExisting(ctx, old, true)
		}
		return nyaliStatus(old), nil
	}
	// Refresh the original operation before deciding whether another attempt is
	// allowed. A stale local pending flag must not block a verified failed leg.
	for _, old := range p.Store.Snapshot() {
		if old.LoanID != id || !old.Open() {
			continue
		}
		if err := p.reconcile(ctx, old.Created.In(nyaliZone).Format("2006-01-02")); err != nil {
			return "retry_processing", nil
		}
		old, _ = p.Store.Lookup(old.Ref)
		if old.Status == "Failed" {
			break
		}
		same := old.BorrowerHash == nyali.Caller(canonical) && old.ClientID == c.ID && old.Payer == payer && old.Amount == a && (old.InitiatorHash == "" || old.InitiatorHash == nyali.Caller(initiator))
		if old.Status == "Successful" {
			if same {
				if err := p.Store.BindRetry(old.Ref, "USSD-"+key); err != nil {
					return "retry_processing", nil
				}
				return nyaliStatus(old), nil
			}
			return "previous_payment_received", nil
		}
		if same {
			if err := p.Store.BindRetry(old.Ref, "USSD-"+key); err != nil {
				return "retry_processing", nil
			}
			return p.retryExisting(ctx, old, false)
		}
		return "existing_pending", nil
	}
	if !p.Ready(ctx) {
		return "unavailable", nil
	}
	found := false
	for _, l := range c.Loans {
		if l.ID == id {
			ok, e := nyaliPayable(l)
			if e != nil || !ok {
				return "balance_changed", nil
			}
			total, e := nyali.Cents(l.Outstanding.Total.String())
			requested, _ := nyali.Cents(a)
			if e != nil || requested > total {
				return "balance_changed", nil
			}
			found = true
			break
		}
	}
	if !found {
		return "balance_changed", nil
	}
	intent := nyali.Entry{Ref: "USSD-" + key, BorrowerHash: nyali.Caller(canonical), InitiatorHash: nyali.Caller(initiator), ClientID: c.ID, LoanID: id, Payer: payer, Amount: a}
	if p.deferCollection(ctx) {
		intent.DispatchState = "waiting_response"
		intent.DispatchExpires = time.Now().Add(3 * time.Minute)
	}
	r, fresh, e := p.Store.Reserve(intent)
	if e != nil {
		return "unavailable", nil
	}
	if !fresh {
		// An exact-reference replay was handled above. A different request is
		// blocked by an unresolved operation on this loan, even if the caller
		// changes the amount or paying wallet. No new prompt was requested.
		return "existing_pending", nil
	}
	if p.deferCollection(ctx) {
		p.releaseAfterResponse(ctx, r.Ref)
		return "queued", nil
	}
	result, e := p.Client.Collect(ctx, id, payer, a, r.Ref)
	if e != nil {
		r.Status = "Unknown"
		r.ErrorCode = "INITIATION_UNCONFIRMED"
		var api *nyali.APIError
		if errors.As(e, &api) && !api.Uncertain {
			r.Status = "Failed"
			r.ErrorCode = fmt.Sprintf("NOT_SUBMITTED_HTTP_%d", api.Status)
			if api.Status == 503 {
				p.disabledUntil.Store(time.Now().Add(time.Minute).Unix())
			}
		}
		if se := p.Store.Update(r); se != nil {
			return "processing", nil
		}
		if r.Status == "Failed" {
			return "unavailable", nil
		}
		return "processing", nil
	}
	r.Status = result.Status
	r.Posted = result.Posted
	r.ProviderReference = result.Reference
	if e = p.Store.Update(r); e != nil {
		return "processing", nil
	}
	return nyaliStatus(r), nil
}

var nyaliZone = time.FixedZone("CAT", 2*60*60)

func (p *NyaliPayments) reconcile(ctx context.Context, day string) error {
	var response nyali.Payments
	var e error
	from, to := day, day
	for _, r := range p.Store.Snapshot() {
		local := r.Created.In(nyaliZone)
		if !r.Open() || local.Format("2006-01-02") != day {
			continue
		}
		if local.Hour() == 0 && local.Minute() < 3 {
			from = local.AddDate(0, 0, -1).Format("2006-01-02")
		}
		if local.Hour() == 23 && local.Minute() >= 57 {
			to = local.AddDate(0, 0, 1).Format("2006-01-02")
		}
	}
	if ranged, ok := p.Client.(interface {
		PaymentsRange(context.Context, string, string) (nyali.Payments, error)
	}); ok && (from != to) {
		response, e = ranged.PaymentsRange(ctx, from, to)
	} else {
		response, e = p.Client.Payments(ctx, day)
	}
	if e != nil {
		return e
	}
	records := p.Store.Snapshot()
	byRef := map[string]nyali.Payment{}
	for _, payment := range response.Payments {
		if _, exists := byRef[payment.External]; exists {
			return errors.New("duplicate Nyali external reference")
		}
		byRef[payment.External] = payment
	}
	for _, r := range records {
		if r.Created.In(nyaliZone).Format("2006-01-02") != day || !r.Open() {
			continue
		}
		payment, ok := byRef[r.Ref]
		if !ok {
			continue
		} // never infer failure from a capped/absent list entry
		amount, ae := nyali.Amount(payment.Amount.String())
		payer, pe := nyali.Phone(payment.MSISDN)
		match := ae == nil && pe == nil && payment.Reference != "" && payment.LoanID == r.LoanID && amount == r.Amount && payer == r.Payer && payment.Currency == "ZMW" && (r.ProviderReference == "" || r.ProviderReference == payment.Reference)
		if !match {
			r.ErrorCode = "PROVIDER_DETAILS_MISMATCH"
			if e = p.Store.Update(r); e != nil {
				return e
			}
			continue
		}
		switch payment.Status {
		case "Pending", "Submitting", "Unknown", "Failed", "Successful":
		default:
			continue
		}
		if payment.Posted && payment.Status != "Successful" {
			continue
		}
		r.Status = payment.Status
		r.Posted = payment.Posted
		r.ProviderReference = payment.Reference
		r.ErrorCode = ""
		if e = p.Store.Update(r); e != nil {
			return e
		}
	}
	if len(response.Payments) >= 500 || response.Count > len(response.Payments) {
		log.Printf("Nyali payment listing reached its window limit; unmatched attempts remain unresolved")
	}
	return nil
}
func (p *NyaliPayments) Status(ctx context.Context, phone string, id int64) (string, error) {
	entries := p.Store.Snapshot()
	for i := len(entries) - 1; i >= 0; i-- {
		r := entries[i]
		if r.LoanID == id && r.InitiatorHash == nyali.Caller(phone) {
			if r.Open() {
				if err := p.reconcile(ctx, r.Created.In(nyaliZone).Format("2006-01-02")); err != nil {
					return "processing", nil
				}
				r, _ = p.Store.Lookup(r.Ref)
			}
			return nyaliStatus(r), nil
		}
	}
	c, e := p.customer(ctx, phone, false)
	if e != nil {
		return "", e
	}
	r, ok := p.Store.Latest(phone, id)
	if !ok {
		return "none", nil
	}
	if r.ClientID != c.ID {
		return "", errors.New("Nyali account mismatch")
	}
	if r.Open() {
		if e = p.reconcile(ctx, r.Created.In(nyaliZone).Format("2006-01-02")); e != nil {
			return "processing", nil
		}
		r, _ = p.Store.Latest(phone, id)
	}
	return nyaliStatus(r), nil
}
func (p *NyaliPayments) Reference(phone string, id int64) string {
	r, ok := p.Store.Latest(phone, id)
	if !ok {
		return ""
	}
	return r.ShortRef()
}

// Run batches status reads per day, leaving all unknown outcomes reserved.
// Reconciliation never initiates or repeats a collection.
func (p *NyaliPayments) Run(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	last := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			days := map[string]bool{}
			aged := 0
			for _, r := range p.Store.Snapshot() {
				if !r.Open() {
					continue
				}
				day := r.Created.In(nyaliZone).Format("2006-01-02")
				days[day] = true
				if time.Since(r.Created) > 3*time.Minute {
					aged++
				}
			}
			if aged > 0 {
				log.Printf("Nyali reconciliation requires follow-up: aged_attempts=%d", aged)
			}
			ordered := make([]string, 0, len(days))
			for day := range days {
				ordered = append(ordered, day)
			}
			sort.Slice(ordered, func(i, j int) bool {
				if last[ordered[i]].Equal(last[ordered[j]]) {
					return ordered[i] < ordered[j]
				}
				return last[ordered[i]].Before(last[ordered[j]])
			})
			for _, day := range ordered {
				if time.Since(last[day]) < 15*time.Second {
					continue
				}
				c, cancel := context.WithTimeout(ctx, 4*time.Second)
				e := p.reconcile(c, day)
				cancel()
				last[day] = time.Now()
				if e != nil {
					log.Printf("Nyali status reconciliation deferred; attempts remain reserved")
				}
				break
			}
		}
	}
}

func (p *NyaliPayments) BackendName() string { return "nyali" }
func (p *NyaliPayments) NormalizeAmount(value string) (string, bool) {
	a, e := nyali.Amount(value)
	return a, e == nil
}

// Retry only the original immutable provider command. Nyali's supplied contract
// guarantees that reusing external_reference returns the existing payment. This
// does not promise that Nyali/mobile money will display a second handset prompt.
func (p *NyaliPayments) retryExisting(ctx context.Context, r nyali.Entry, refresh bool) (string, error) {
	if refresh {
		if err := p.reconcile(ctx, r.Created.In(nyaliZone).Format("2006-01-02")); err != nil {
			return "retry_processing", nil
		}
		r, _ = p.Store.Lookup(r.Ref)
	}
	if !r.Open() || r.Status == "Successful" {
		return nyaliStatus(r), nil
	}
	if !p.Ready(ctx) || r.ErrorCode == "PROVIDER_DETAILS_MISMATCH" || r.ErrorCode == "PROVIDER_STATUS_CONFLICT" {
		return "retry_processing", nil
	}
	if p.deferCollection(ctx) {
		if queued, err := p.Store.QueueDispatch(r.Ref); err != nil || !queued {
			return "retry_processing", nil
		}
		p.releaseAfterResponse(ctx, r.Ref)
		return "retry_queued", nil
	}
	result, err := p.Client.Collect(ctx, r.LoanID, r.Payer, r.Amount, r.Ref)
	if err != nil {
		// Rejection/timeout of a repeat request cannot establish that the original
		// payment failed. Leave it reserved until verified financial evidence exists.
		return "retry_processing", nil
	}
	if r.ProviderReference != "" && r.ProviderReference != result.Reference {
		return "retry_processing", nil
	}
	r.Status, r.Posted, r.ProviderReference = result.Status, result.Posted, result.Reference
	r.ErrorCode = ""
	if err = p.Store.Update(r); err != nil {
		return "retry_processing", nil
	}
	r, _ = p.Store.Lookup(r.Ref)
	switch r.Status {
	case "Pending":
		return "retry_pending", nil
	case "Unknown", "Submitting":
		return "retry_processing", nil
	default:
		return nyaliStatus(r), nil
	}
}

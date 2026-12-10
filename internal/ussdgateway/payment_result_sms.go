package ussdgateway

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"time"

	"github.com/Mightyfin/mightyfin-ussd/internal/nyali"
)

type PaymentResultSMS struct {
	Phone    string `json:"phone"`
	External string `json:"external_reference"`
	Provider string `json:"provider_reference"`
	LoanID   int64  `json:"loan_id"`
	Amount   string `json:"amount"`
	Outcome  string `json:"outcome"`
	Posted   bool   `json:"posted"`
}
type ResultNotifier interface {
	Notify(context.Context, PaymentResultSMS) (string, error)
}
type ResultSMSClient struct{ PaymentClient }

func (p *ResultSMSClient) Notify(ctx context.Context, sms PaymentResultSMS) (string, error) {
	raw, err := p.call(ctx, "/v1/payment-result-sms", sms)
	if err != nil {
		return "", err
	}
	var result struct {
		Status string `json:"status"`
	}
	if err = json.Unmarshal(raw, &result); err != nil {
		return "", err
	}
	switch result.Status {
	case "accepted", "unknown":
		return result.Status, nil
	default:
		return "", errors.New("SMS result not final")
	}
}
func smsOutcome(r nyali.Entry, from time.Time) string {
	if r.Created.Before(from) || r.ProviderReference == "" || r.ErrorCode != "" {
		return ""
	}
	if r.Status == "Successful" && r.Posted && r.SMSPaid == "" {
		return "paid"
	}
	if r.Status == "Failed" && !r.Posted && r.SMSFailed == "" {
		return "failed"
	}
	return ""
}
func (p *NyaliPayments) notifyPaymentResults(ctx context.Context) {
	if p.Notifier == nil || p.SMSFrom.IsZero() || !p.Store.Healthy() {
		return
	}
	candidates := map[string]bool{}
	for _, r := range p.Store.Snapshot() {
		if smsOutcome(r, p.SMSFrom) != "" {
			candidates[r.Created.In(nyaliZone).Format("2006-01-02")] = true
		}
	}
	days := []string{}
	for day := range candidates {
		days = append(days, day)
	}
	sort.Strings(days)
	for _, day := range days {
		if ctx.Err() != nil {
			return
		}
		// Reverify even terminal journal entries before announcing money outcomes.
		evidence, err := p.Client.Payments(ctx, day)
		if err != nil {
			log.Printf("Nyali result SMS verification deferred")
			continue
		}
		byRef := map[string]nyali.Payment{}
		duplicates := map[string]bool{}
		for _, payment := range evidence.Payments {
			if _, exists := byRef[payment.External]; exists {
				duplicates[payment.External] = true
			}
			byRef[payment.External] = payment
		}
		for _, r := range p.Store.Snapshot() {
			outcome := smsOutcome(r, p.SMSFrom)
			if outcome == "" || r.Created.In(nyaliZone).Format("2006-01-02") != day {
				continue
			}
			payment, ok := byRef[r.Ref]
			if !ok || duplicates[r.Ref] {
				continue
			}
			amount, ae := nyali.Amount(payment.Amount.String())
			payer, pe := nyali.Phone(payment.MSISDN)
			if ae != nil || pe != nil || amount != r.Amount || payer != r.Payer || payment.Currency != "ZMW" || payment.Reference != r.ProviderReference || payment.LoanID != r.LoanID {
				continue
			}
			if (outcome == "paid" && (payment.Status != "Successful" || !payment.Posted)) || (outcome == "failed" && (payment.Status != "Failed" || payment.Posted)) {
				continue
			}
			// Separate timeout from the USSD callback and financial reconciliation worker.
			sendCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
			state, err := p.Notifier.Notify(sendCtx, PaymentResultSMS{Phone: r.Payer, External: r.Ref, Provider: r.ProviderReference, LoanID: r.LoanID, Amount: r.Amount, Outcome: outcome, Posted: r.Posted})
			cancel()
			if err != nil {
				log.Printf("Nyali result SMS acknowledgement deferred")
				continue
			}
			if err = p.Store.MarkSMS(r.Ref, outcome, state); err != nil {
				log.Printf("Nyali SMS evidence persistence requires review")
				return
			}
			log.Printf("Nyali result SMS: ref=%s outcome=%s delivery=%s", r.ShortRef(), outcome, state)
		}
	}
}
func (p *NyaliPayments) RunNotifications(ctx context.Context) {
	p.notifyPaymentResults(ctx)
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.notifyPaymentResults(ctx)
		}
	}
}

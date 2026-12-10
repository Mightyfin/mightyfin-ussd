package ussdgateway

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mightyfin/mightyfin-ussd/internal/nyali"
)

type fixtureResultNotifier struct {
	calls []PaymentResultSMS
	state string
	err   error
}

func (f *fixtureResultNotifier) Notify(_ context.Context, s PaymentResultSMS) (string, error) {
	f.calls = append(f.calls, s)
	return f.state, f.err
}
func TestOnlyVerifiedFinalPaymentsNotifyPayer(t *testing.T) {
	for _, tc := range []struct {
		local, remote        string
		posted, remotePosted bool
		want                 string
	}{
		{"Pending", "Pending", false, false, ""}, {"Unknown", "Unknown", false, false, ""}, {"Submitting", "Submitting", false, false, ""},
		{"Successful", "Successful", false, false, ""}, {"Successful", "Successful", true, true, "paid"},
		{"Failed", "Failed", false, false, "failed"}, {"Failed", "Pending", false, false, ""},
		{"Successful", "Failed", true, false, ""}, {"Failed", "Failed", false, true, ""},
	} {
		t.Run(tc.local+tc.remote+tc.want, func(t *testing.T) {
			p, api, _, _ := newNyaliFixture(t)
			status, _ := p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", strings.Repeat("a", 64))
			if status != "pending" {
				t.Fatal(status)
			}
			r := p.Store.Snapshot()[0]
			r.Status = tc.local
			r.Posted = tc.posted
			if err := p.Store.Update(r); err != nil {
				t.Fatal(err)
			}
			api.listed = []nyali.Payment{{Reference: r.ProviderReference, External: r.Ref, LoanID: r.LoanID, MSISDN: r.Payer, Amount: "20.00", Currency: "ZMW", Status: tc.remote, Posted: tc.remotePosted}}
			notifier := &fixtureResultNotifier{state: "accepted"}
			p.Notifier = notifier
			p.SMSFrom = time.Now().Add(-time.Hour)
			p.notifyPaymentResults(context.Background())
			if tc.want == "" {
				if len(notifier.calls) != 0 {
					t.Fatal("nonfinal or conflicting result notified")
				}
				return
			}
			if len(notifier.calls) != 1 || notifier.calls[0].Outcome != tc.want || notifier.calls[0].Phone != "260970000002" {
				t.Fatal(notifier.calls)
			}
			p.notifyPaymentResults(context.Background())
			if len(notifier.calls) != 1 {
				t.Fatal("status refresh duplicated SMS")
			}
		})
	}
}
func TestSMSMismatchCutoffAndRestartDeduplication(t *testing.T) {
	p, api, key, path := newNyaliFixture(t)
	p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "20", strings.Repeat("b", 64))
	r := p.Store.Snapshot()[0]
	r.Status = "Failed"
	p.Store.Update(r)
	payment := nyali.Payment{Reference: r.ProviderReference, External: r.Ref, LoanID: 42, MSISDN: r.Payer, Amount: "21.00", Currency: "ZMW", Status: "Failed"}
	api.listed = []nyali.Payment{payment}
	notifier := &fixtureResultNotifier{state: "accepted"}
	p.Notifier = notifier
	p.SMSFrom = time.Now().Add(-time.Hour)
	p.notifyPaymentResults(context.Background())
	if len(notifier.calls) != 0 {
		t.Fatal("amount mismatch notified")
	}
	api.listed[0].Amount = "20.00"
	api.listed = append(api.listed, api.listed[0])
	p.notifyPaymentResults(context.Background())
	if len(notifier.calls) != 0 {
		t.Fatal("duplicate evidence notified")
	}
	api.listed = api.listed[:1]
	p.SMSFrom = time.Now().Add(time.Hour)
	p.notifyPaymentResults(context.Background())
	if len(notifier.calls) != 0 {
		t.Fatal("historical payment notified")
	}
	p.SMSFrom = time.Now().Add(-time.Hour)
	notifier.err = errors.New("transport unavailable")
	p.notifyPaymentResults(context.Background())
	if len(notifier.calls) != 1 {
		t.Fatal(notifier.calls)
	}
	stored, _ := p.Store.Lookup(r.Ref)
	if stored.SMSFailed != "" {
		t.Fatal("failed transport marked delivered")
	}
	notifier.err = nil
	notifier.state = "unknown"
	p.notifyPaymentResults(context.Background())
	p.notifyPaymentResults(context.Background())
	if len(notifier.calls) != 2 {
		t.Fatal("uncertain delivery repeated")
	}
	p.Store.Close()
	reopened, err := nyali.OpenStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	p.Store = reopened
	p.notifyPaymentResults(context.Background())
	if len(notifier.calls) != 2 {
		t.Fatal("restart resent SMS")
	}
	stored, _ = p.Store.Lookup(r.Ref)
	if stored.Status != "Failed" || stored.Posted || stored.SMSFailed != "unknown" {
		t.Fatal("SMS changed money result", stored)
	}
}
func TestNotificationMetadataCannotBeOverwrittenByFinancialRefresh(t *testing.T) {
	s, err := nyali.OpenStore(filepath.Join(t.TempDir(), "sms.enc"), []byte(strings.Repeat("x", 32)))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, _, _ := s.Reserve(nyali.Entry{Ref: "fixture", LoanID: 42})
	if err = s.MarkSMS(r.Ref, "paid", "accepted"); err == nil {
		t.Fatal("pending money notified")
	}
	r.Status = "Successful"
	r.Posted = true
	s.Update(r)
	if err = s.MarkSMS(r.Ref, "paid", "accepted"); err != nil {
		t.Fatal(err)
	}
	s.Update(r)
	current, _ := s.Lookup(r.Ref)
	if current.SMSPaid != "accepted" {
		t.Fatal("financial refresh lost SMS receipt")
	}
}

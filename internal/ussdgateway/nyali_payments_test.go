package ussdgateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Mightyfin/mightyfin-ussd/internal/nyali"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeNyaliAPI struct {
	customer     nyali.Customer
	empty        bool
	verifyErr    error
	calls        int
	err          error
	listed       []nyali.Payment
	verifyPhones []string
	lastPayer    string
	lastRef      string
	collectRefs  []string
	amount       string
	posted       bool
	status       string
	paymentErr   error
}

func (f *fakeNyaliAPI) Verify(_ context.Context, phone string) (nyali.VerifyResponse, error) {
	f.verifyPhones = append(f.verifyPhones, phone)
	if f.verifyErr != nil {
		return nyali.VerifyResponse{}, f.verifyErr
	}
	if f.empty {
		return nyali.VerifyResponse{OK: true}, nil
	}
	return nyali.VerifyResponse{OK: true, Clients: []nyali.Customer{f.customer}}, nil
}
func (f *fakeNyaliAPI) Collect(_ context.Context, id int64, payer, amount, ref string) (nyali.Collection, error) {
	f.calls++
	f.lastPayer = payer
	f.lastRef = ref
	f.collectRefs = append(f.collectRefs, ref)
	f.amount = amount
	if f.err != nil {
		return nyali.Collection{}, f.err
	}
	status := f.status
	if status == "" {
		status = "Pending"
	}
	return nyali.Collection{OK: true, Payment: nyali.Payment{Reference: "provider-fixture", External: ref, LoanID: id, MSISDN: payer, Amount: json.Number(amount), Status: status, Posted: f.posted}}, nil
}
func (f *fakeNyaliAPI) Payments(context.Context, string) (nyali.Payments, error) {
	return nyali.Payments{OK: true, Count: len(f.listed), Payments: f.listed}, f.paymentErr
}
func newNyaliFixture(t *testing.T) (*NyaliPayments, *fakeNyaliAPI, []byte, string) {
	t.Helper()
	key := []byte(strings.Repeat("x", 32))
	path := filepath.Join(t.TempDir(), "payments.enc")
	store, e := nyali.OpenStore(path, key)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(store.Close)
	api := &fakeNyaliAPI{customer: nyali.Customer{ID: 3, Name: "George Fixture", Mobile: "+260 970 000 001", Loans: []nyali.Loan{{ID: 42, Status: "disbursed", Outstanding: nyali.Outstanding{Total: "1000", Arrears: "0"}, Next: &nyali.Installment{TotalDue: "250", DueDate: "2026-12-09"}}}}}
	return &NyaliPayments{Client: api, Store: store}, api, key, path
}
func TestNyaliHandsetCollectionAndPostedState(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	for _, step := range []struct{ answer, kind, want, flow string }{
		{"29", "1", "Welcome George", "FC"}, {"1", "2", "Borrower number +260970000001", "FC"},
		{"1", "2", "Next K250.00", "FC"}, {"1", "2", "Enter payment amount", "FC"},
		{"25", "2", "Payment number +260970000001", "FC"},
		{"2", "2", "Enter the mobile-money number", "FC"}, {"0970000002", "2", "Payment number +260970000002", "FC"},
		{"1", "2", "From +260970000002", "FC"}, {"1", "2", "Please wait for the payment prompt.", "FB"},
		{"1", "2", "Please wait for the payment prompt.", "FB"},
	} {
		w := hobby(s, "nyali-flow", "0970000001", step.answer, step.kind)
		if w.Code != 200 || w.Header().Get("FreeFlow") != step.flow || !strings.Contains(w.Body.String(), step.want) || phoneUnits(w.Body.String()) > 160 || strings.Contains(strings.ToLower(w.Body.String()), "nyali") || strings.Contains(strings.ToLower(w.Body.String()), "lipila") {
			t.Fatal(step, w.Code, w.Body.String())
		}
	}
	if api.calls != 1 || api.lastPayer != "260970000002" {
		t.Fatal(api.calls, api.lastPayer)
	}
	for _, phone := range api.verifyPhones {
		if phone != "260970000001" && phone != "260970000002" {
			t.Fatal("unexpected identity lookup", phone)
		}
	}
	if api.verifyPhones[len(api.verifyPhones)-1] != "260970000001" {
		t.Fatal("payment did not reverify the selected borrower")
	}
	api.listed = []nyali.Payment{{Reference: "provider-fixture", External: api.lastRef, LoanID: 42, MSISDN: api.lastPayer, Amount: "25.00", Currency: "ZMW", Status: "Successful", Posted: false}}
	status, e := p.Status(context.Background(), "260970000001", 42)
	if e != nil || status != "posting_pending" {
		t.Fatal(status, e)
	}
	api.listed[0].Posted = true
	status, e = p.Status(context.Background(), "260970000001", 42)
	if e != nil || status != "completed" {
		t.Fatal(status, e)
	}
	api.customer.Loans = nil

	loans, e := p.Loans(context.Background(), "260970000001", true)
	if e != nil || len(loans) != 1 || loans[0].ID != 42 {
		t.Fatal("closed-loan receipt lost", loans, e)
	}
}
func TestNyaliRestartUnknownAndNoNewReference(t *testing.T) {
	p, api, key, path := newNyaliFixture(t)
	api.err = &nyali.APIError{Status: 500, Uncertain: true}
	original := strings.Repeat("a", 64)
	status, e := p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "25", original)
	if e != nil || status != "processing" {
		t.Fatal(status, e)
	}
	p.Store.Close()
	store, e := nyali.OpenStore(path, key)
	if e != nil {
		t.Fatal(e)
	}
	defer store.Close()
	p.Store = store
	for _, ref := range []string{original, original} {
		p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "25", ref)
	}
	if api.calls != 3 {
		t.Fatal("explicit retries were not submitted", api.calls)
	}
	for _, ref := range api.collectRefs {
		if ref != "USSD-"+original {
			t.Fatal("retry changed financial reference", ref)
		}
	}
	// Absence from the list is never failure, even when the result window is full.
	api.listed = nil
	status, e = p.Status(context.Background(), "260970000001", 42)
	if e != nil || status != "processing" {
		t.Fatal(status, e)
	}
}
func TestNyaliOwnershipAndProviderMismatch(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	p.CollectFrom(context.Background(), "260970000001", "260970000002", 999, "25", strings.Repeat("c", 64))
	if api.calls != 0 {
		t.Fatal("foreign loan charged")
	}
	api.customer.Mobile = "260970000099"
	if _, e := p.Loans(context.Background(), "260970000001", false); e == nil {
		t.Fatal("foreign account disclosed")
	}
	api.customer.Mobile = "260970000001"
	p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "25", strings.Repeat("d", 64))
	api.listed = []nyali.Payment{{Reference: "provider-fixture", External: api.lastRef, LoanID: 42, MSISDN: api.lastPayer, Amount: "26.00", Currency: "ZMW", Status: "Successful", Posted: true}}
	status, e := p.Status(context.Background(), "260970000001", 42)
	if e != nil || status == "completed" {
		t.Fatal("mismatch claimed posted", status, e)
	}
	api.paymentErr = errors.New("offline")
	status, _ = p.Status(context.Background(), "260970000001", 42)
	if status != "processing" {
		t.Fatal(status)
	}
}
func TestNyaliEligibilityAndAmount(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	for _, state := range []string{"pending", "approved", "reviewed"} {
		api.customer.Loans[0].Status = state

		loans, e := p.Loans(context.Background(), "260970000001", false)
		if e != nil || len(loans) != 0 {
			t.Fatal(state, loans, e)
		}
	}
	api.customer.Loans[0].Status = "disbursed"
	api.customer.Loans[0].Outstanding.Total = "0"

	loans, e := p.Loans(context.Background(), "260970000001", false)
	if e != nil || len(loans) != 0 {
		t.Fatal(loans, e)
	}
	api.customer.Loans[0].Outstanding.Total = "1000"

	status, _ := p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "1000.01", strings.Repeat("e", 64))
	if status != "balance_changed" || api.calls != 0 {
		t.Fatal(status)
	}
	api.err = &nyali.APIError{Status: 503, Reason: "collections disabled"}
	status, _ = p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "1", strings.Repeat("f", 64))
	if status != "unavailable" || p.Ready(context.Background()) {
		t.Fatal(status)
	}
	if time.Now().Unix() >= p.disabledUntil.Load() {
		t.Fatal("provider pause not respected")
	}
}

func TestNyaliRequestMemoAndUnknownCaller(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	api.empty = true
	ctx := nyaliRequestContext(context.Background())
	p.Welcome(ctx, "260970000001")
	if found, err := p.HasPayable(ctx, "260970000001"); err != nil || found {
		t.Fatal(found, err)
	}
	if len(api.verifyPhones) != 1 {
		t.Fatal("repeated lookup within initial callback", api.verifyPhones)
	}
	if _, err := p.Loans(context.Background(), "260970000001", false); err == nil {
		t.Fatal("unknown caller treated as settled account")
	}
	api.empty = false
	if found, err := p.HasPayable(nyaliRequestContext(context.Background()), "260970000001"); err != nil || !found {
		t.Fatal("new callback used stale result", found, err)
	}
	api.verifyErr = errors.New("offline")
	ctx = nyaliRequestContext(context.Background())
	count := len(api.verifyPhones)
	p.Welcome(ctx, "260970000001")
	p.HasPayable(ctx, "260970000001")
	if len(api.verifyPhones) != count+1 {
		t.Fatal("outage caused duplicate lookup")
	}
}

func TestNyaliReplayAfterLoanClosesAndPause(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	key := strings.Repeat("a", 64)
	p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "25", key)
	entry, _ := p.Store.Lookup("USSD-" + key)
	entry.Status, entry.Posted = "Successful", true
	if err := p.Store.Update(entry); err != nil {
		t.Fatal(err)
	}
	api.customer.Loans = nil
	status, err := p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "25", key)
	if err != nil || status != "completed" || api.calls != 1 {
		t.Fatal("completed retry lost after settlement", status, err, api.calls)
	}
	status, _ = p.CollectFrom(context.Background(), "260970000001", "260970000002", 42, "26", key)
	if status != "unavailable" || api.calls != 1 {
		t.Fatal("changed payload replay allowed", status, api.calls)
	}
	p.disabledUntil.Store(time.Now().Add(time.Minute).Unix())
	api.customer.Loans = []nyali.Loan{{ID: 43, Status: "disbursed", Outstanding: nyali.Outstanding{Total: "1000"}}}
	status, _ = p.CollectFrom(context.Background(), "260970000001", "260970000002", 43, "25", strings.Repeat("b", 64))
	if status != "unavailable" || api.calls != 1 {
		t.Fatal("provider pause bypassed", status, api.calls)
	}
}
func TestNyaliAmountCorrectionAndCancel(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	for _, step := range []struct{ answer, kind, want string }{
		{"29", "1", "Welcome George"}, {"1", "2", "Borrower number"}, {"1", "2", "Select loan"}, {"1", "2", "Maximum K1000.00"},
		{"bad", "2", "positive amount"}, {"-1", "2", "positive amount"}, {"0.001", "2", "positive amount"}, {"1000.01", "2", "exceeds the loan balance"},
		{"20", "2", "Payment number"}, {"*", "2", "Maximum K1000.00"}, {"25", "2", "Payment number"}, {"1", "2", "Pay ZMW 25.00"}, {"0", "2", "No new request was submitted"},
	} {
		w := hobby(s, "nyali-correct-amount", "0970000001", step.answer, step.kind)
		if w.Code != 200 || !strings.Contains(w.Body.String(), step.want) || phoneUnits(w.Body.String()) > 160 {
			t.Fatal(step, w.Code, w.Body.String())
		}
	}
	if api.calls != 0 || len(p.Store.Snapshot()) != 0 {
		t.Fatal("correction or cancel initiated a charge")
	}
	if shown, ok := paymentDisplayAmount("10000000.01"); !ok || shown != "10000000.01" {
		t.Fatal(shown, ok)
	}
}

func TestNyaliScheduleCannotExceedBalance(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	for _, tc := range []struct{ arrears, next, want, label string }{
		{"0", "5750", "", ""}, {"0", "250", "250.00", "Next"}, {"1200", "250", "", ""}, {"500", "250", "500.00", "Due"},
	} {
		api.customer.Loans[0].Outstanding = nyali.Outstanding{Total: "1000", Arrears: json.Number(tc.arrears)}
		api.customer.Loans[0].Next = &nyali.Installment{TotalDue: json.Number(tc.next)}
		loans, err := p.Loans(context.Background(), "260970000001", false)
		if err != nil || len(loans) != 1 || loans[0].Due != tc.want || loans[0].DueLabel != tc.label || loans[0].Outstanding != "1000.00" {
			t.Fatal(tc, loans, err)
		}
	}
}

type slowNyaliLookup struct{}

func (*slowNyaliLookup) Verify(ctx context.Context, _ string) (nyali.VerifyResponse, error) {
	<-ctx.Done()
	return nyali.VerifyResponse{}, ctx.Err()
}
func (*slowNyaliLookup) Collect(context.Context, int64, string, string, string) (nyali.Collection, error) {
	return nyali.Collection{}, errors.New("unexpected collection")
}
func (*slowNyaliLookup) Payments(context.Context, string) (nyali.Payments, error) {
	return nyali.Payments{}, errors.New("unexpected status")
}
func TestSlowNyaliDoesNotBlockLoanEnquiry(t *testing.T) {
	p, _, _, _ := newNyaliFixture(t)
	p.Client = &slowNyaliLookup{}
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	start := time.Now()
	w := hobby(s, "slow-nyali-enquiry", "0970000001", "29", "1")
	if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" || !strings.Contains(w.Body.String(), "1 Apply for a loan") || time.Since(start) > 2500*time.Millisecond {
		t.Fatal(w.Code, w.Body.String(), time.Since(start))
	}
	w = hobby(s, "slow-nyali-enquiry", "0970000001", "1", "2")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "record your loan enquiry") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestNyaliMemberRemainingInstalment(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	// The partner can return group totals alongside member totals. The adapter
	// must use only the selected member's outstanding and remaining instalment.
	var response nyali.VerifyResponse
	if err := json.Unmarshal([]byte(`{"ok":true,"clients":[{"client_id":3,"name":"Fixture Member","mobile":"0970000001","loans":[{"loan_id":42,"loan_type":"group","status":"disbursed","outstanding":{"total":3174.46,"arrears":0},"next_installment":{"total_due":3852.5,"remaining_due":3174.46},"group_outstanding":{"total":35535},"group_next_installment":{"total_due":43125,"remaining_due":35535}}]}]}`), &response); err != nil {
		t.Fatal(err)
	}
	api.customer = response.Clients[0]
	for _, tc := range []struct{ remaining, want string }{
		{"3174.46", "3174.46"}, {"500", "500.00"}, {"0", ""}, {"99999", ""}, {"invalid", ""},
	} {
		api.customer.Loans[0].Next.RemainingDue = json.Number(tc.remaining)
		loans, err := p.Loans(context.Background(), "260970000001", false)
		if err != nil || len(loans) != 1 || loans[0].Outstanding != "3174.46" || loans[0].Due != tc.want {
			t.Fatal(tc, loans, err)
		}
	}
}

func TestBorrowerAndPayerSeparateAcrossHandsetFlow(t *testing.T) {
	for _, thirdParty := range []bool{false, true} {
		for _, alternatePayer := range []bool{false, true} {
			t.Run(fmt.Sprintf("thirdparty=%t/alternatepayer=%t", thirdParty, alternatePayer), func(t *testing.T) {
				p, api, _, _ := newNyaliFixture(t)
				caller := "260970000001"
				if thirdParty {
					caller = "260970000003"
				}
				payer := caller
				if alternatePayer {
					payer = "260970000002"
				}
				// The test caller has no loan when paying for another borrower.
				s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
				sid := fmt.Sprintf("split-%t-%t", thirdParty, alternatePayer)
				step := func(answer, kind, want, flow string) {
					t.Helper()
					w := hobby(s, sid, caller, answer, kind)
					if w.Code != 200 || w.Header().Get("FreeFlow") != flow || !strings.Contains(w.Body.String(), want) || phoneUnits(w.Body.String()) > 160 {
						t.Fatal(answer, w.Code, w.Body.String())
					}
				}
				step("29", "1", "Welcome", "FC")
				menu := "1"
				if thirdParty {
					menu = "2"
				}
				step(menu, "2", "Borrower number +"+caller, "FC")
				if thirdParty {
					step("2", "2", "Enter the borrower", "FC")
					step("bad", "2", "valid borrower", "FC")
					step("0970000001", "2", "Borrower number +260970000001", "FC")
				}
				step("1", "2", "Select loan", "FC")
				step("1", "2", "Enter payment amount", "FC")
				step("20", "2", "Payment number +"+caller, "FC")
				if alternatePayer {
					step("2", "2", "Enter the mobile-money number", "FC")
					step("123", "2", "valid mobile-money number", "FC")
					step("0970000002", "2", "Payment number +260970000002", "FC")
				}
				step("1", "2", "Borrower +260970000001", "FC")
				if api.calls != 0 || len(p.Store.Snapshot()) != 0 {
					t.Fatal("charge before final confirmation")
				}
				step("1", "2", "Please wait for the payment prompt.", "FB")
				step("1", "2", "Please wait for the payment prompt.", "FB")
				if api.calls != 1 || api.lastPayer != payer {
					t.Fatal("wrong payer/duplicate", api.calls, api.lastPayer)
				}
				entry := p.Store.Snapshot()[0]
				if entry.BorrowerHash != nyali.Caller("260970000001") || entry.InitiatorHash != nyali.Caller(caller) || entry.Payer != payer {
					t.Fatal("borrower/initiator/payer mixed", entry)
				}
				api.empty = true // Caller can still check their own payment receipt without a borrower account.
				history, err := p.Loans(context.Background(), caller, true)
				if err != nil || len(history) != 1 || history[0].ID != 42 {
					t.Fatal(history, err)
				}
				status, err := p.Status(context.Background(), caller, 42)
				if err != nil || status != "pending" {
					t.Fatal(status, err)
				}
				if _, err = p.Status(context.Background(), "260970000099", 42); err == nil {
					t.Fatal("unrelated caller read receipt")
				}
			})
		}
	}
}

func TestBorrowerPayerNavigationClearsStaleChoices(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	for _, tc := range []struct{ input, kind, want string }{
		{"29", "1", "Welcome"}, {"1", "2", "Borrower number"}, {"2", "2", "Enter the borrower"}, {"*", "2", "Borrower number"},
		{"1", "2", "Select loan"}, {"1", "2", "Enter payment amount"}, {"20", "2", "Payment number"},
		{"2", "2", "Enter the mobile-money number"}, {"0970000002", "2", "Payment number +260970000002"}, {"1", "2", "From +260970000002"},
		{"*", "2", "Payment number"}, {"*", "2", "Enter payment amount"}, {"1", "2", "Payment number +260970000001"},
		{"1", "2", "1 Confirm"}, {"2", "2", "1 Confirm payment"},
	} {
		w := hobby(s, "split-navigation", "0970000001", tc.input, tc.kind)
		if !strings.Contains(w.Body.String(), tc.want) {
			t.Fatal(tc, w.Body.String())
		}
	}
	if api.calls != 0 {
		t.Fatal("navigation/repeated digit charged")
	}
}

func TestOnBehalfIndependentAttemptsAndReceiptIsolation(t *testing.T) {
	p, api, key, path := newNyaliFixture(t)
	original := strings.Repeat("d", 64)
	status, err := p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", original)
	if err != nil || status != "pending" {
		t.Fatal(status, err)
	}
	// A second initiator can explicitly fund a new attempt on the same loan.
	status, err = p.CollectFor(context.Background(), "260970000004", "260970000001", "260970000004", 42, "30", strings.Repeat("e", 64))
	if err != nil || status != "pending" || api.calls != 2 {
		t.Fatal(status, err, api.calls)
	}
	p.Store.Close()
	reopened, err := nyali.OpenStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	p.Store = reopened
	api.empty = true
	loans, err := p.Loans(context.Background(), "260970000003", true)
	if err != nil || len(loans) != 1 || loans[0].ID != 42 {
		t.Fatal("initiator receipt lost after restart", loans, err)
	}
	if _, err = p.Status(context.Background(), "260970000005", 42); err == nil {
		t.Fatal("unrelated caller gained another caller's receipt")
	}
	if _, err = p.Status(context.Background(), "260970000002", 42); err == nil {
		t.Fatal("payer wallet gained borrower access")
	}
	if api.calls != 2 {
		t.Fatal("receipt lookup initiated another payment")
	}
}

func TestDifferentPayerCanConfirmNewPaymentWhileEarlierAttemptPending(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	// A real unresolved attempt exists for this loan from a different wallet.
	p.CollectFor(context.Background(), "260970000001", "260970000001", "260970000002", 42, "20", strings.Repeat("d", 64))
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	for _, step := range []struct{ input, kind, want string }{
		{"29", "1", "Welcome"}, {"1", "2", "Borrower number"}, {"1", "2", "Select loan"}, {"1", "2", "Enter payment amount"},
		{"25", "2", "Payment number +260970000001"}, {"1", "2", "1 Confirm payment"}, {"1", "2", "Please wait for the payment prompt"},
	} {
		w := hobby(s, "pending-other-wallet", "0970000001", step.input, step.kind)
		if w.Code != 200 || !strings.Contains(w.Body.String(), step.want) || phoneUnits(w.Body.String()) > 160 {
			t.Fatal(step, w.Code, w.Body.String())
		}
		if strings.Contains(step.want, "Please wait") && w.Header().Get("FreeFlow") != "FB" {
			t.Fatal("confirmed attempt did not close", w.Body.String())
		}
	}
	if api.calls != 2 || api.lastPayer != "260970000001" || api.collectRefs[0] == api.collectRefs[1] {
		t.Fatal("new wallet payment was blocked", api.calls, api.lastPayer)
	}
	if got := hobbitonOutcome("END A payment is already pending for this loan. No new prompt was sent."); got != "existing_payment_pending" {
		t.Fatal(got)
	}
}

func TestExplicitRetryUsesOriginalReferenceAndProviderResult(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	original := strings.Repeat("a", 64)
	p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", original)
	status, err := p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", original)
	if err != nil || status != "retry_pending" || api.calls != 2 || api.collectRefs[0] != api.collectRefs[1] || len(p.Store.Snapshot()) != 1 {
		t.Fatal(status, err, api.collectRefs)
	}
	// A failed HTTP repeat does not change the original financial status.
	api.err = &nyali.APIError{Status: 422, Uncertain: false}
	status, err = p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", original)
	record, _ := p.Store.Lookup("USSD-" + original)
	if err != nil || status != "retry_processing" || record.Status != "Pending" {
		t.Fatal(status, err, record.Status)
	}
}

func TestVerifiedFailureUnblocksNewPayingWallet(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	original := strings.Repeat("a", 64)
	p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", original)
	old := p.Store.Snapshot()[0]
	api.listed = []nyali.Payment{{Reference: old.ProviderReference, External: old.Ref, LoanID: 42, MSISDN: old.Payer, Amount: "20.00", Currency: "ZMW", Status: "Failed"}}
	if err := p.reconcile(context.Background(), old.Created.In(nyaliZone).Format("2006-01-02")); err != nil {
		t.Fatal(err)
	}
	status, err := p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000004", 42, "25", strings.Repeat("b", 64))
	if err != nil || status != "pending" || api.calls != 2 || api.lastPayer != "260970000004" || api.collectRefs[0] == api.collectRefs[1] {
		t.Fatal(status, err, api.collectRefs)
	}
	old, _ = p.Store.Lookup(old.Ref)
	if old.Status != "Failed" {
		t.Fatal("failed leg not reconciled")
	}
}

func TestNewConfirmedAttemptChecksCurrentLoanBalance(t *testing.T) {
	for _, settled := range []bool{false, true} {
		p, api, _, _ := newNyaliFixture(t)
		p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", strings.Repeat("a", 64))
		old := p.Store.Snapshot()[0]
		old.Status = "Successful"
		old.Posted = true
		if err := p.Store.Update(old); err != nil {
			t.Fatal(err)
		}
		want, calls := "pending", 2
		if settled {
			api.customer.Loans[0].Outstanding.Total = "0"
			want, calls = "balance_changed", 1
		}
		status, err := p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", strings.Repeat("b", 64))
		if err != nil || status != want || api.calls != calls {
			t.Fatal(settled, status, err, api.calls)
		}
	}
}

func TestRetryAliasSurvivesCompletionAndRestart(t *testing.T) {
	p, api, key, path := newNyaliFixture(t)
	original, retry := strings.Repeat("a", 64), strings.Repeat("b", 64)
	p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", original)
	if err := p.Store.BindRetry("USSD-"+original, "USSD-"+retry); err != nil {
		t.Fatal(err)
	}
	old, _ := p.Store.Lookup("USSD-" + original)
	old.Status = "Successful"
	old.Posted = true
	if err := p.Store.Update(old); err != nil {
		t.Fatal(err)
	}
	p.Store.Close()
	reopened, err := nyali.OpenStore(path, key)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	p.Store = reopened
	before := api.calls
	status, err := p.CollectFor(context.Background(), "260970000003", "260970000001", "260970000002", 42, "20", retry)
	if err != nil || status != "completed" || api.calls != before || len(p.Store.Snapshot()) != 1 {
		t.Fatal("retry became a new charge", status, err, api.calls)
	}
}

func TestNewHandsetConfirmationAcrossSessionsStartsIndependentAttempt(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	for attempt, session := range []string{"first-payment", "retry-payment"} {
		for _, step := range []struct{ input, kind, want string }{
			{"29", "1", "Welcome"}, {"1", "2", "Borrower number"}, {"1", "2", "Select loan"}, {"1", "2", "Enter payment amount"},
			{"20", "2", "Payment number +260970000001"}, {"1", "2", "1 Confirm payment"},
		} {
			w := hobby(s, session, "0970000001", step.input, step.kind)
			if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" || !strings.Contains(w.Body.String(), step.want) {
				t.Fatal(attempt, step, w.Code, w.Body.String())
			}
		}
		want := "Please wait for the payment prompt"

		w := hobby(s, session, "0970000001", "1", "2")
		if w.Code != 200 || w.Header().Get("FreeFlow") != "FB" || !strings.Contains(w.Body.String(), want) || phoneUnits(w.Body.String()) > 160 {
			t.Fatal(attempt, w.Code, w.Body.String())
		}
	}
	if api.calls != 2 || api.collectRefs[0] == api.collectRefs[1] || len(p.Store.Snapshot()) != 2 {
		t.Fatal("new handset confirmation was suppressed", api.collectRefs)
	}
}

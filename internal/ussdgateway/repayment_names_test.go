package ussdgateway

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Mightyfin/mightyfin-ussd/internal/nyali"
)

type repaymentNameAPI struct {
	*fakeNyaliAPI
	customers   map[string]nyali.Customer
	unavailable bool
}

func (a *repaymentNameAPI) Verify(_ context.Context, phone string) (nyali.VerifyResponse, error) {
	if a.unavailable {
		return nyali.VerifyResponse{}, errors.New("offline")
	}
	if c, ok := a.customers[phone]; ok {
		return nyali.VerifyResponse{OK: true, Clients: []nyali.Customer{c}}, nil
	}
	return nyali.VerifyResponse{OK: true}, nil
}
func TestBorrowerAndPayingNumberNamesStaySeparate(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	borrower := api.customer
	borrower.Name = "Brenda Borrower"
	source := &repaymentNameAPI{fakeNyaliAPI: api, customers: map[string]nyali.Customer{
		"260970000001": borrower,
		"260970000003": {ID: 33, Name: "Alice Caller", Mobile: "260970000003"},
		"260970000002": {ID: 22, Name: "Peter Wallet", Mobile: "260970000002"},
	}}
	p.Client = source
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	sid, phone := "repayment-names", "0970000003"
	hobby(s, sid, phone, "29", "1")
	step := func(input string, wants ...string) string {
		t.Helper()
		w := hobby(s, sid, phone, input, "2")
		text := w.Body.String()
		if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" || phoneUnits(text) > 160 {
			t.Fatal(input, w.Code, text)
		}
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Fatal(input, want, text)
			}
		}
		return text
	}
	step("2", "Alice Caller", "Borrower number +260970000003")
	step("2", "Enter the borrower")
	text := step("0970000001", "Brenda Borrower", "Borrower number +260970000001")
	if strings.Contains(text, "Alice Caller") {
		t.Fatal("caller name used for entered borrower")
	}
	step("1", "Select loan")
	step("1", "Enter payment amount")
	text = step("20", "Alice Caller", "Payment number +260970000003")
	if strings.Contains(text, "Brenda Borrower") {
		t.Fatal("borrower name used for caller wallet")
	}
	step("2", "Enter the mobile-money number")
	step("0970000002", "Peter Wallet", "Payment number +260970000002")
	step("2", "Enter the mobile-money number")
	text = step("0970000004", "Payment number +260970000004")
	if strings.Contains(text, "Peter Wallet") || strings.Contains(text, "Brenda Borrower") || strings.Contains(text, "Alice Caller") {
		t.Fatal("unregistered wallet retained a stale name", text)
	}
	step("1", "Borrower +260970000001", "From +260970000004", "1 Confirm payment")
	// The unknown wallet remains eligible to pay; loan ownership stays with Brenda.
	w := hobby(s, sid, phone, "1", "2")
	if w.Code != 200 || w.Header().Get("FreeFlow") != "FB" || api.calls != 1 || api.lastPayer != "260970000004" {
		t.Fatal(w.Code, w.Body.String(), api.calls, api.lastPayer)
	}
}

func TestNamesUnavailableNeverReuseAnotherPerson(t *testing.T) {
	for _, unavailable := range []bool{false, true} {
		p, api, _, _ := newNyaliFixture(t)
		borrower := api.customer
		borrower.Name = strings.Repeat("Long Name ", 20)
		source := &repaymentNameAPI{fakeNyaliAPI: api, customers: map[string]nyali.Customer{"260970000001": borrower}}
		p.Client = source
		s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
		hobby(s, "name-fallback", "0970000001", "29", "1")
		w := hobby(s, "name-fallback", "0970000001", "1", "2")
		if !strings.Contains(w.Body.String(), "Long Name") || phoneUnits(w.Body.String()) > 160 {
			t.Fatal(w.Body.String())
		}
		hobby(s, "name-fallback", "0970000001", "2", "2")
		source.unavailable = unavailable
		w = hobby(s, "name-fallback", "0970000001", "0970000004", "2")
		if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" || !strings.Contains(w.Body.String(), "Borrower number +260970000004") || strings.Contains(w.Body.String(), "Long Name") || api.calls != 0 {
			t.Fatal(unavailable, w.Code, w.Body.String())
		}
	}
}

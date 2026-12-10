package ussdgateway

import (
	"strings"
	"testing"
)

func TestPaymentMistakesPreserveStepAndRequireExplicitConfirmation(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	p.DeferCollections = true
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	sid, phone := "payment-input-recovery", "0970000001"
	hobby(s, sid, phone, "29", "1")
	answer := func(input, want string) {
		t.Helper()
		w := hobby(s, sid, phone, input, "2")
		if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" || !strings.Contains(w.Body.String(), want) || phoneUnits(w.Body.String()) > 160 {
			t.Fatal(input, w.Code, w.Body.String())
		}
	}
	mistakes := func(want string, inputs ...string) {
		t.Helper()
		c := s.sessions["hobbiton:"+sid]
		stage, path, borrower, payer := c.last, c.hobbyPaymentPath, c.hobbyBorrowerPhone, c.hobbyPayerPhone
		for _, input := range inputs {
			answer(input, want)
			if c.last != stage || c.hobbyPaymentPath != path || c.hobbyBorrowerPhone != borrower || c.hobbyPayerPhone != payer || api.calls != 0 || len(p.Store.Snapshot()) != 0 {
				t.Fatal("wrong input advanced payment", input, c.last, c.hobbyPaymentPath)
			}
		}
	}
	mistakes("1 Repay", "", "abc", "9")
	answer("1", "Borrower number")
	mistakes("Borrower number", "", "abc", "9")
	answer("2", "Enter the borrower")
	mistakes("valid borrower phone", "", "abc", "123")
	answer("0970000001", "Borrower number")
	answer("1", "Select loan")
	mistakes("Select loan", "", "abc", "-1", "9", "1.0")
	answer("1", "Enter payment amount")
	mistakes("Maximum K1000.00", "", "abc", "-20", "1.234", "1001")
	answer("20", "Payment number")
	mistakes("Payment number", "", "abc", "9")
	answer("2", "Enter the mobile-money number")
	mistakes("valid mobile-money number", "", "abc", "123")
	answer("0970000002", "Payment number +260970000002")
	mistakes("Payment number +260970000002", "", "abc", "9")
	answer("1", "1 Confirm payment")
	mistakes("1 Confirm payment", "", "abc", "9", "2", "2", "22", "2.0", "**")
	c := s.sessions["hobbiton:"+sid]
	if !strings.HasSuffix(c.hobbyPaymentPath, "*20.00") || c.hobbyPayerPhone != "260970000002" {
		t.Fatal("review details lost")
	}
	w := hobby(s, sid, phone, "1", "2")
	if w.Code != 200 || w.Header().Get("FreeFlow") != "FB" || !strings.Contains(w.Body.String(), "Please wait for the mobile-money prompt") || len(p.Store.Snapshot()) != 1 || api.calls != 0 {
		t.Fatal("corrected confirmation failed", w.Code, w.Body.String())
	}
}

func TestLeadMistakesPreserveValidatedDataAndAvoidMutations(t *testing.T) {
	leads := &testLeads{}
	s := &Server{Key: testKey, Leads: leads, Reader: &fakeReader{}}
	sid, phone := "lead-input-recovery", "0970000001"
	hobby(s, sid, phone, "29", "1")
	answer := func(input, want string) {
		t.Helper()
		w := hobby(s, sid, phone, input, "2")
		if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" || !strings.Contains(w.Body.String(), want) || phoneUnits(w.Body.String()) > 160 {
			t.Fatal(input, w.Code, w.Body.String())
		}
	}
	mistakes := func(want string, inputs ...string) {
		t.Helper()
		c := s.sessions["hobbiton:"+sid]
		stage, ref, product, calls := c.last, c.leadRecord.Reference, c.leadRecord.ProductID, len(leads.actions)
		for _, input := range inputs {
			answer(input, want)
			if c.last != stage || c.leadRecord.Reference != ref || c.leadRecord.ProductID != product || len(leads.actions) != calls {
				t.Fatal("wrong input changed lead", input, leads.actions)
			}
		}
	}
	mistakes("1 Apply", "", "abc", "9")
	answer("1", "2 Continue")
	mistakes("2 Continue", "", "abc", "9")
	answer("2", "Choose loan product")
	mistakes("Choose loan product", "", "abc", "9")
	answer("1", "Min K100.00")
	mistakes("Min K100.00", "", "abc", "-1", "99", "1001", "1.234")
	answer("500", "Your full name")
	mistakes("Enter your name", "", "1", "@@@")
	answer("Example Person", "Requested: K500.00")
	mistakes("Requested: K500.00", "", "abc", "9")
	if *s.sessions["hobbiton:"+sid].leadRecord.Amount != "500.00" {
		t.Fatal("amount lost")
	}
	w := hobby(s, sid, phone, "1", "2")
	if w.Code != 200 || w.Header().Get("FreeFlow") != "FB" || !strings.Contains(w.Body.String(), "recorded") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestNonnumericMistakeWithoutLeadBackendStaysOnMenu(t *testing.T) {
	s := &Server{Key: testKey, Reader: &fakeReader{}}
	hobby(s, "browse-input-recovery", "0970000001", "29", "1")
	for _, input := range []string{"", "abc", "-1"} {
		w := hobby(s, "browse-input-recovery", "0970000001", input, "2")
		if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" || !strings.Contains(w.Body.String(), "1 Loan products") {
			t.Fatal(input, w.Code, w.Body.String())
		}
	}
}

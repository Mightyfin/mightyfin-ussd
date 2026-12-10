package ussdgateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

func TestPaymentClosingMessageOverHTTP(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	p.DeferCollections = true
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	server := httptest.NewServer(s)
	defer server.Close()
	for i, input := range []string{"29", "1", "1", "1", "20", "2", "0970000002", "1", "1"} {
		kind := "2"
		if i == 0 {
			kind = "1"
		}
		q := url.Values{"SESSION_ID": {"closing-wire-test"}, "MSISDN": {"0970000001"}, "INPUT": {input}, "RequestType": {kind}}
		req, err := http.NewRequest("GET", server.URL+"/ussd?"+q.Encode(), nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+testKey)
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal("incomplete body", err)
		}
		if res.StatusCode != 200 {
			t.Fatal(i, res.StatusCode, string(body))
		}
		if i == 8 {
			want := "Please wait a few seconds for the mobile-money prompt. Enter your PIN only on that prompt."
			if string(body) != want || res.Header.Get("FreeFlow") != "FB" || res.Header.Get("Content-Type") != "text/plain; charset=utf-8" || res.Header.Get("Content-Length") != strconv.Itoa(len(want)) || api.calls != 0 {
				t.Fatal("invalid closing response", res.Header, string(body), api.calls)
			}
		} else if res.Header.Get("FreeFlow") != "FC" {
			t.Fatal(i, string(body))
		}
	}
}

type failedClosingWrite struct{ http.ResponseWriter }

func (failedClosingWrite) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestFailedClosingWriteNeverReleasesPayment(t *testing.T) {
	p, api, _, _ := newNyaliFixture(t)
	p.DeferCollections = true
	s := &Server{Key: testKey, Payments: p, Leads: &testLeads{}, Reader: &fakeReader{}}
	for i, input := range []string{"29", "1", "1", "1", "20", "1"} {
		kind := "2"
		if i == 0 {
			kind = "1"
		}
		w := hobby(s, "failed-close", "0970000001", input, kind)
		if w.Code != 200 || w.Header().Get("FreeFlow") != "FC" {
			t.Fatal(i, w.Code, w.Body.String())
		}
	}
	q := url.Values{"SESSION_ID": {"failed-close"}, "MSISDN": {"0970000001"}, "INPUT": {"1"}, "RequestType": {"2"}}
	req := httptest.NewRequest("GET", "/ussd?"+q.Encode(), nil)
	req.Header.Set("Authorization", "Bearer "+testKey)
	w := httptest.NewRecorder()
	s.ServeHTTP(failedClosingWrite{w}, req)
	rows := p.Store.Snapshot()
	if len(rows) != 1 || rows[0].DispatchState != "waiting_response" || api.calls != 0 {
		t.Fatal("failed response released payment", rows, api.calls)
	}
}

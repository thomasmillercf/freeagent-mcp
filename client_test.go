package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGetFollowsPaginationAndMerges(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") == "" {
			t.Error("missing User-Agent")
		}
		if r.URL.Query().Get("view") != "unexplained" {
			t.Errorf("query param not passed through: %s", r.URL.RawQuery)
		}
		switch r.URL.Query().Get("page") {
		case "", "1":
			w.Header().Set("Link", fmt.Sprintf(`<%s/v2/bank_transactions?page=2&view=unexplained>; rel="next", <x>; rel="last"`, srv.URL))
			fmt.Fprint(w, `{"bank_transactions":[{"id":1},{"id":2}]}`)
		case "2":
			fmt.Fprint(w, `{"bank_transactions":[{"id":3}]}`)
		}
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL + "/v2", HTTP: srv.Client()}
	res, err := c.Get(context.Background(), "/bank_transactions", map[string]string{"view": "unexplained"})
	if err != nil {
		t.Fatal(err)
	}
	items := res.Data["bank_transactions"].([]any)
	if len(items) != 3 || res.Pages != 2 || res.Truncated {
		t.Fatalf("got %d items, %d pages, truncated=%v", len(items), res.Pages, res.Truncated)
	}
}

func TestGetStopsAtMaxPages(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", fmt.Sprintf(`<%s/v2/x?page=99>; rel="next"`, srv.URL))
		fmt.Fprint(w, `{"x":[1]}`)
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL + "/v2", HTTP: srv.Client(), MaxPages: 2}
	res, err := c.Get(context.Background(), "/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Pages != 2 || !res.Truncated {
		t.Fatalf("pages=%d truncated=%v", res.Pages, res.Truncated)
	}
}

func TestBuildURLRejectsAbsoluteAndTraversal(t *testing.T) {
	c := &Client{BaseURL: "https://api.freeagent.com/v2"}
	for _, p := range []string{"https://evil.com/x", "invoices", "/../secrets"} {
		if _, err := c.buildURL(p, nil); err == nil {
			t.Errorf("expected error for %q", p)
		}
	}
}

func TestAPIErrorIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"errors":{"error":{"message":"nope"}}}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/v2", HTTP: srv.Client()}
	if _, err := c.Get(context.Background(), "/company", nil); err == nil {
		t.Fatal("expected error")
	}
}

func TestEmptyListIsNotNull(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"bills":[]}`)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL + "/v2", HTTP: srv.Client()}
	res, err := c.Get(context.Background(), "/bills", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res.Data)
	if string(b) != `{"bills":[]}` {
		t.Fatalf("got %s", b)
	}
}

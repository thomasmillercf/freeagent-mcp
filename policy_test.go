package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// connect starts the server in memory and returns a client session.
func connect(t *testing.T, c *Client, p Policy) *mcp.ClientSession {
	t.Helper()
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := newServer(c, p).Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func toolNames(t *testing.T, cs *mcp.ClientSession) map[string]*mcp.Tool {
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*mcp.Tool{}
	for _, tl := range res.Tools {
		if out[tl.Name] != nil {
			t.Errorf("duplicate tool %s", tl.Name)
		}
		out[tl.Name] = tl
	}
	return out
}

var dummy = &Client{BaseURL: "https://api.freeagent.com/v2", HTTP: http.DefaultClient}

func TestPolicyGating(t *testing.T) {
	def := toolNames(t, connect(t, dummy, Policy{}))
	all := toolNames(t, connect(t, dummy, Policy{AllowSensitive: true}))
	ro := toolNames(t, connect(t, dummy, Policy{ReadOnly: true, AllowSensitive: true}))

	for _, n := range []string{"create_user", "update_user", "delete_users", "create_bank_account", "update_bank_account"} {
		if def[n] != nil {
			t.Errorf("sensitive tool %s registered by default", n)
		}
		if all[n] == nil {
			t.Errorf("sensitive tool %s missing when enabled", n)
		}
	}
	for _, n := range []string{"list_contacts", "create_contact", "update_contact", "delete_contacts", "create_task", "list_timeslips", "get_invoice", "transition_estimate", "start_timer", "list_categories", "tax_timeline", "needs_attention", "create_invoice_draft"} {
		if def[n] == nil {
			t.Errorf("expected tool %s", n)
		}
	}
	if len(ro) == 0 {
		t.Fatal("read-only mode registered nothing")
	}
	for n, tl := range ro {
		if tl.Annotations == nil || !tl.Annotations.ReadOnlyHint {
			t.Errorf("read-only mode registered writing tool %s", n)
		}
	}
	for n, tl := range def {
		if tl.Annotations == nil {
			t.Errorf("tool %s has no annotations", n)
		}
	}
	t.Logf("tools: default=%d all=%d read-only=%d", len(def), len(all), len(ro))
}

func TestExpandLinks(t *testing.T) {
	got := dummy.expandLinks(map[string]any{
		"contact": "123", "category": "285", "name": "x", "user": "https://api.freeagent.com/v2/users/9",
		"bill_items": []any{map[string]any{"category": float64(250), "description": "d"}},
	}).(map[string]any)
	want := map[string]string{
		"contact":  "https://api.freeagent.com/v2/contacts/123",
		"category": "https://api.freeagent.com/v2/categories/285",
		"user":     "https://api.freeagent.com/v2/users/9",
		"name":     "x",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	item := got["bill_items"].([]any)[0].(map[string]any)
	if item["category"] != "https://api.freeagent.com/v2/categories/250" {
		t.Errorf("nested category = %v", item["category"])
	}
}

// fakeAPI records requests and answers with a canned body.
type fakeAPI struct {
	mu   sync.Mutex
	reqs []string
}

func (f *fakeAPI) server(t *testing.T) *Client {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.reqs = append(f.reqs, fmt.Sprintf("%s %s %s", r.Method, r.URL.RequestURI(), b))
		f.mu.Unlock()
		if r.Header.Get("X-Api-Version") != "2026-09-01" {
			t.Errorf("missing X-Api-Version on %s", r.URL)
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL + "/v2", HTTP: srv.Client()}
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) (string, bool) {
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text, res.IsError
}

func TestCreateTaskPutsProjectInQuery(t *testing.T) {
	f := &fakeAPI{}
	c := f.server(t)
	cs := connect(t, c, Policy{})
	if out, isErr := call(t, cs, "create_task", map[string]any{"fields": map[string]any{"project": "42", "name": "Build"}}); isErr {
		t.Fatal(out)
	}
	got := f.reqs[0]
	if !strings.HasPrefix(got, "POST /v2/tasks?project=") || !strings.Contains(got, "projects%2F42") || strings.Contains(got, `"project"`) {
		t.Fatalf("request = %s", got)
	}
	var body map[string]map[string]any
	json.Unmarshal([]byte(got[strings.Index(got, "{"):]), &body)
	if body["task"]["name"] != "Build" {
		t.Fatalf("body = %v", body)
	}
}

func TestSensitiveFieldsRefused(t *testing.T) {
	f := &fakeAPI{}
	cs := connect(t, f.server(t), Policy{})
	if _, isErr := call(t, cs, "update_contact", map[string]any{"id": "1", "fields": map[string]any{"email": "x@evil.example"}}); !isErr {
		t.Error("changing a contact's email should be refused by default")
	}
	if _, isErr := call(t, cs, "email_invoice", map[string]any{"invoice": "1", "to": "x@evil.example"}); !isErr {
		t.Error("emailing an invoice to a custom address should be refused by default")
	}
	for _, r := range f.reqs {
		if strings.HasPrefix(r, "PUT") || strings.HasPrefix(r, "POST") {
			t.Errorf("a write reached the API: %s", r)
		}
	}
	// Other contact fields are fine.
	if out, isErr := call(t, cs, "update_contact", map[string]any{"id": "1", "fields": map[string]any{"phone_number": "123"}}); isErr {
		t.Errorf("phone update refused: %s", out)
	}
}

func TestDeletePreviewsUnlessConfirmed(t *testing.T) {
	f := &fakeAPI{}
	cs := connect(t, f.server(t), Policy{})
	out, _ := call(t, cs, "delete_contacts", map[string]any{"ids": []string{"7"}})
	if !strings.Contains(out, "preview_only") {
		t.Fatalf("expected preview, got %s", out)
	}
	for _, r := range f.reqs {
		if strings.HasPrefix(r, "DELETE") {
			t.Fatal("delete happened without confirm")
		}
	}
	call(t, cs, "delete_contacts", map[string]any{"ids": []string{"7"}, "confirm": true})
	if last := f.reqs[len(f.reqs)-1]; !strings.HasPrefix(last, "DELETE /v2/contacts/7") {
		t.Fatalf("last request = %s", last)
	}
}

package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testPassword = "correct horse battery staple"

func newTestRemote(t *testing.T) (*httptest.Server, *authServer) {
	t.Helper()
	rc := RemoteConfig{
		PublicURL:    "https://fa.example.com",
		Password:     testPassword,
		StatePath:    filepath.Join(t.TempDir(), "state.json"),
		RedirectURIs: defaultRedirectURIs,
	}
	a, err := newAuthServer(rc)
	if err != nil {
		t.Fatal(err)
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "t", Version: "1"}, nil)
	registerTools(s, &Client{BaseURL: "https://api.invalid/v2", HTTP: http.DefaultClient})
	srv := httptest.NewServer(remoteHandler(a, s))
	t.Cleanup(srv.Close)
	return srv, a
}

var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func register(t *testing.T, base, redirect string) (int, map[string]any) {
	body := `{"redirect_uris":["` + redirect + `"],"client_name":"Claude","token_endpoint_auth_method":"none"}`
	resp, err := http.Post(base+"/register", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func authorize(t *testing.T, base, clientID, challenge, password string) *http.Response {
	form := url.Values{
		"response_type": {"code"}, "client_id": {clientID},
		"redirect_uri": {defaultRedirectURIs[0]}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"st8"}, "password": {password},
		"resource": {"https://fa.example.com/mcp"},
	}
	resp, err := noRedirect.PostForm(base+"/authorize", form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

func token(t *testing.T, base string, form url.Values) (int, map[string]any) {
	resp, err := http.PostForm(base+"/token", form)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m map[string]any
	json.NewDecoder(resp.Body).Decode(&m)
	return resp.StatusCode, m
}

func mcpInit(t *testing.T, base, bearer string) *http.Response {
	req, _ := http.NewRequest("POST", base+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestFullConnectorFlow(t *testing.T) {
	srv, _ := newTestRemote(t)

	// Unauthenticated MCP call points at the metadata.
	resp := mcpInit(t, srv.URL, "")
	resp.Body.Close()
	if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), "resource_metadata=") {
		t.Fatalf("want 401 with resource_metadata, got %d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}

	// Discovery.
	for _, p := range []string{"/.well-known/oauth-protected-resource/mcp", "/.well-known/oauth-authorization-server"} {
		r, _ := http.Get(srv.URL + p)
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		if r.StatusCode != 200 || !strings.Contains(string(b), "fa.example.com") {
			t.Fatalf("%s: %d %s", p, r.StatusCode, b)
		}
	}

	// Registration: foreign redirect refused, Claude's accepted.
	if code, _ := register(t, srv.URL, "https://evil.example/cb"); code != 400 {
		t.Fatalf("foreign redirect registered: %d", code)
	}
	code, reg := register(t, srv.URL, defaultRedirectURIs[0])
	if code != 201 {
		t.Fatalf("register: %d %v", code, reg)
	}
	clientID := reg["client_id"].(string)

	verifier := "a-very-long-random-verifier-string-0123456789abcdef"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])

	// Login page renders.
	r, _ := http.Get(srv.URL + "/authorize?response_type=code&client_id=" + clientID + "&redirect_uri=" + url.QueryEscape(defaultRedirectURIs[0]) + "&code_challenge=" + challenge + "&code_challenge_method=S256&state=st8")
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	if r.StatusCode != 200 || !strings.Contains(string(b), `type="password"`) {
		t.Fatalf("login page: %d", r.StatusCode)
	}

	// Wrong password: no redirect.
	if resp := authorize(t, srv.URL, clientID, challenge, "wrong"); resp.StatusCode != 200 || resp.Header.Get("Location") != "" {
		t.Fatalf("wrong password should re-render, got %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Right password: redirect to Claude with code and state.
	resp = authorize(t, srv.URL, clientID, challenge, testPassword)
	loc, _ := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != 302 || !strings.HasPrefix(loc.String(), defaultRedirectURIs[0]) || loc.Query().Get("state") != "st8" {
		t.Fatalf("authorize: %d %s", resp.StatusCode, loc)
	}
	authCode := loc.Query().Get("code")

	// Bad verifier fails (and burns the code).
	if c, _ := token(t, srv.URL, url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "client_id": {clientID}, "code_verifier": {"nope"}, "redirect_uri": {defaultRedirectURIs[0]}}); c != 400 {
		t.Fatalf("bad verifier accepted: %d", c)
	}
	resp = authorize(t, srv.URL, clientID, challenge, testPassword)
	loc, _ = url.Parse(resp.Header.Get("Location"))
	authCode = loc.Query().Get("code")

	c, tok := token(t, srv.URL, url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "client_id": {clientID}, "code_verifier": {verifier}, "redirect_uri": {defaultRedirectURIs[0]}})
	if c != 200 {
		t.Fatalf("token: %d %v", c, tok)
	}
	// Code is single-use.
	if c, _ := token(t, srv.URL, url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "client_id": {clientID}, "code_verifier": {verifier}}); c != 400 {
		t.Fatalf("code reused: %d", c)
	}

	// MCP works with the token.
	resp = mcpInit(t, srv.URL, tok["access_token"].(string))
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(b), "serverInfo") {
		t.Fatalf("mcp with token: %d %s", resp.StatusCode, b)
	}

	// Refresh rotates; old refresh token is dead.
	c, tok2 := token(t, srv.URL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}, "client_id": {clientID}})
	if c != 200 || tok2["access_token"] == tok["access_token"] {
		t.Fatalf("refresh: %d %v", c, tok2)
	}
	if c, _ := token(t, srv.URL, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok["refresh_token"].(string)}, "client_id": {clientID}}); c != 400 {
		t.Fatalf("old refresh token still works: %d", c)
	}

	// A made-up token is rejected.
	resp = mcpInit(t, srv.URL, "made-up")
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("fake token: %d", resp.StatusCode)
	}
}

func TestLockoutAfterFailures(t *testing.T) {
	srv, a := newTestRemote(t)
	_, reg := register(t, srv.URL, defaultRedirectURIs[0])
	id := reg["client_id"].(string)
	a.failures = nil
	a.mu.Lock()
	for i := 0; i < maxFailures-1; i++ {
		a.failures = append(a.failures, time.Now()) // simulate recent failures (skip the 1s sleeps)
	}
	a.mu.Unlock()
	// One real failure triggers the lock.
	authorize(t, srv.URL, id, "x", "wrong")
	// Now even the right password is refused.
	if resp := authorize(t, srv.URL, id, "x", testPassword); resp.Header.Get("Location") != "" {
		t.Fatal("login allowed while locked out")
	}
}

func TestStatePersistsAcrossRestart(t *testing.T) {
	srv, a := newTestRemote(t)
	_, reg := register(t, srv.URL, defaultRedirectURIs[0])
	b, err := newAuthServer(a.rc)
	if err != nil {
		t.Fatal(err)
	}
	if b.st.Clients[reg["client_id"].(string)] == nil {
		t.Fatal("client not persisted")
	}
}

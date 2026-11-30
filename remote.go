package main

// Remote (HTTP) mode: serves MCP over Streamable HTTP at /mcp, protected by a
// minimal single-user OAuth 2.1 authorization server so it can be added to
// the Claude apps as a custom connector.
//
// Security model:
//   - Only redirect URIs in an allowlist (Claude's callbacks) can be registered.
//   - Authorization requires the owner's password (CONNECTOR_PASSWORD); 5 wrong
//     attempts lock the login for 15 minutes.
//   - PKCE (S256) is mandatory. Codes are single-use and live 5 minutes.
//   - Access tokens live 1 hour; refresh tokens 90 days and rotate on use.
//   - Only SHA-256 hashes of tokens and secrets are stored on disk.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const (
	accessTTL    = time.Hour
	refreshTTL   = 90 * 24 * time.Hour
	codeTTL      = 5 * time.Minute
	maxFailures  = 5
	lockDuration = 15 * time.Minute
	maxClients   = 50
)

var defaultRedirectURIs = []string{
	"https://claude.ai/api/mcp/auth_callback",
	"https://claude.com/api/mcp/auth_callback",
}

type RemoteConfig struct {
	PublicURL    string // e.g. https://freeagent.example.com (no trailing slash)
	ListenAddr   string
	Password     string
	StatePath    string
	RedirectURIs []string
}

func loadRemoteConfig(cfg Config) (RemoteConfig, error) {
	rc := RemoteConfig{
		PublicURL:  strings.TrimRight(os.Getenv("PUBLIC_URL"), "/"),
		ListenAddr: os.Getenv("LISTEN_ADDR"),
		Password:   os.Getenv("CONNECTOR_PASSWORD"),
		StatePath:  os.Getenv("CONNECTOR_STATE_PATH"),
	}
	if !strings.HasPrefix(rc.PublicURL, "https://") {
		return rc, errors.New("PUBLIC_URL must be set to the https:// address Claude will use")
	}
	if len(rc.Password) < 16 {
		return rc, errors.New("CONNECTOR_PASSWORD must be set and at least 16 characters")
	}
	if rc.ListenAddr == "" {
		rc.ListenAddr = ":8080"
	}
	if rc.StatePath == "" {
		rc.StatePath = filepath.Join(filepath.Dir(cfg.TokenPath), "connector-state.json")
	}
	rc.RedirectURIs = defaultRedirectURIs
	if extra := os.Getenv("CONNECTOR_REDIRECT_URIS"); extra != "" {
		rc.RedirectURIs = append(slices.Clone(defaultRedirectURIs), strings.Split(extra, ",")...)
	}
	return rc, nil
}

// ---------- persisted state ----------

type clientRec struct {
	RedirectURIs []string  `json:"redirect_uris"`
	SecretHash   string    `json:"secret_hash,omitempty"`
	AuthMethod   string    `json:"auth_method"`
	Name         string    `json:"name,omitempty"`
	Created      time.Time `json:"created"`
}

type refreshRec struct {
	ClientID string    `json:"client_id"`
	Expires  time.Time `json:"expires"`
}

type authState struct {
	Clients map[string]*clientRec  `json:"clients"`
	Access  map[string]time.Time   `json:"access"`  // hash -> expiry
	Refresh map[string]*refreshRec `json:"refresh"` // hash -> rec
}

type codeRec struct {
	ClientID, RedirectURI, Challenge string
	Expires                          time.Time
}

type authServer struct {
	rc    RemoteConfig
	mu    sync.Mutex
	st    authState
	codes map[string]codeRec // hash -> rec (memory only)

	failures    []time.Time
	lockedUntil time.Time
}

func randToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func newAuthServer(rc RemoteConfig) (*authServer, error) {
	a := &authServer{rc: rc, codes: map[string]codeRec{}}
	a.st = authState{Clients: map[string]*clientRec{}, Access: map[string]time.Time{}, Refresh: map[string]*refreshRec{}}
	b, err := os.ReadFile(rc.StatePath)
	if err == nil {
		if err := json.Unmarshal(b, &a.st); err != nil {
			return nil, fmt.Errorf("reading %s: %w", rc.StatePath, err)
		}
		if a.st.Clients == nil {
			a.st.Clients = map[string]*clientRec{}
		}
		if a.st.Access == nil {
			a.st.Access = map[string]time.Time{}
		}
		if a.st.Refresh == nil {
			a.st.Refresh = map[string]*refreshRec{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return a, nil
}

// saveLocked prunes expired entries and writes state. Caller holds a.mu.
func (a *authServer) saveLocked() {
	now := time.Now()
	for k, exp := range a.st.Access {
		if now.After(exp) {
			delete(a.st.Access, k)
		}
	}
	for k, r := range a.st.Refresh {
		if now.After(r.Expires) {
			delete(a.st.Refresh, k)
		}
	}
	if len(a.st.Clients) > maxClients {
		ids := make([]string, 0, len(a.st.Clients))
		for id := range a.st.Clients {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return a.st.Clients[ids[i]].Created.Before(a.st.Clients[ids[j]].Created) })
		for _, id := range ids[:len(ids)-maxClients] {
			delete(a.st.Clients, id)
		}
	}
	b, _ := json.MarshalIndent(a.st, "", "  ")
	if err := os.MkdirAll(filepath.Dir(a.rc.StatePath), 0o700); err != nil {
		log.Printf("state dir: %v", err)
		return
	}
	tmp := a.rc.StatePath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Printf("save state: %v", err)
		return
	}
	if err := os.Rename(tmp, a.rc.StatePath); err != nil {
		log.Printf("save state: %v", err)
	}
}

// ---------- handlers ----------

func (a *authServer) resourceURL() string { return a.rc.PublicURL + "/mcp" }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthErr(w http.ResponseWriter, code int, errCode, desc string) {
	writeJSON(w, code, map[string]string{"error": errCode, "error_description": desc})
}

func (a *authServer) handleASMetadata(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	writeJSON(w, 200, map[string]any{
		"issuer":                                a.rc.PublicURL,
		"authorization_endpoint":                a.rc.PublicURL + "/authorize",
		"token_endpoint":                        a.rc.PublicURL + "/token",
		"registration_endpoint":                 a.rc.PublicURL + "/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none", "client_secret_post", "client_secret_basic"},
		"scopes_supported":                      []string{"freeagent"},
	})
}

func (a *authServer) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
		AuthMethod   string   `json:"token_endpoint_auth_method"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		oauthErr(w, 400, "invalid_client_metadata", "bad JSON")
		return
	}
	if len(req.RedirectURIs) == 0 {
		oauthErr(w, 400, "invalid_redirect_uri", "redirect_uris required")
		return
	}
	for _, u := range req.RedirectURIs {
		if !slices.Contains(a.rc.RedirectURIs, u) {
			log.Printf("register: rejected redirect_uri %q", u)
			oauthErr(w, 400, "invalid_redirect_uri", "redirect_uri not allowed: "+u)
			return
		}
	}
	method := req.AuthMethod
	switch method {
	case "client_secret_post", "client_secret_basic", "none":
	default:
		method = "none"
	}
	id := "c_" + randToken()[:24]
	rec := &clientRec{RedirectURIs: req.RedirectURIs, AuthMethod: method, Name: truncate(req.ClientName, 100), Created: time.Now()}
	resp := map[string]any{
		"client_id":                  id,
		"client_id_issued_at":        rec.Created.Unix(),
		"redirect_uris":              req.RedirectURIs,
		"token_endpoint_auth_method": method,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
	}
	if method != "none" {
		secret := randToken()
		rec.SecretHash = hashOf(secret)
		resp["client_secret"] = secret
		resp["client_secret_expires_at"] = 0
	}
	a.mu.Lock()
	a.st.Clients[id] = rec
	a.saveLocked()
	a.mu.Unlock()
	log.Printf("register: new client %s (%s)", id, rec.Name)
	writeJSON(w, 201, resp)
}

var loginPage = template.Must(template.New("login").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>FreeAgent connector</title>
<style>
body{font-family:system-ui,sans-serif;background:#f4f4f5;color:#18181b;display:flex;min-height:100vh;align-items:center;justify-content:center;margin:0;padding:16px}
form{background:#fff;padding:28px;border-radius:12px;max-width:360px;width:100%;box-shadow:0 1px 3px #0002}
h1{font-size:1.2rem;margin:0 0 6px}p{color:#52525b;font-size:.9rem;margin:0 0 18px}
input[type=password]{width:100%;box-sizing:border-box;padding:10px;font-size:1rem;border:1px solid #d4d4d8;border-radius:8px}
button{margin-top:14px;width:100%;padding:10px;font-size:1rem;border:0;border-radius:8px;background:#18181b;color:#fff;cursor:pointer}
.err{color:#b91c1c;font-size:.9rem;margin-bottom:12px}
</style></head><body>
<form method="post" action="/authorize">
<h1>Allow access to FreeAgent?</h1>
<p>{{.ClientName}} is asking to read and change your FreeAgent account.</p>
{{if .Error}}<div class="err">{{.Error}}</div>{{end}}
{{range $k, $v := .Hidden}}<input type="hidden" name="{{$k}}" value="{{$v}}">{{end}}
<input type="password" name="password" placeholder="Connector password" autofocus required autocomplete="current-password">
<button type="submit">Allow</button>
</form></body></html>`))

func (a *authServer) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	p := func(k string) string { return r.Form.Get(k) }
	clientID, redirectURI := p("client_id"), p("redirect_uri")

	a.mu.Lock()
	client := a.st.Clients[clientID]
	a.mu.Unlock()
	// Errors before the redirect URI is trusted are shown, not redirected.
	if client == nil {
		http.Error(w, "unknown client_id — remove and re-add the connector in Claude", 400)
		return
	}
	if !slices.Contains(client.RedirectURIs, redirectURI) {
		http.Error(w, "redirect_uri not registered for this client", 400)
		return
	}
	redirectErr := func(code, desc string) {
		u, _ := url.Parse(redirectURI)
		q := u.Query()
		q.Set("error", code)
		q.Set("error_description", desc)
		if s := p("state"); s != "" {
			q.Set("state", s)
		}
		u.RawQuery = q.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	if p("response_type") != "code" {
		redirectErr("unsupported_response_type", "only code is supported")
		return
	}
	if p("code_challenge") == "" || p("code_challenge_method") != "S256" {
		redirectErr("invalid_request", "PKCE with S256 is required")
		return
	}
	if res := p("resource"); res != "" && strings.TrimRight(res, "/") != a.resourceURL() && strings.TrimRight(res, "/") != a.rc.PublicURL {
		redirectErr("invalid_target", "unknown resource")
		return
	}

	hidden := map[string]string{}
	for _, k := range []string{"response_type", "client_id", "redirect_uri", "code_challenge", "code_challenge_method", "state", "resource", "scope"} {
		if v := p(k); v != "" {
			hidden[k] = v
		}
	}
	name := client.Name
	if name == "" {
		name = "An app"
	}
	render := func(msg string) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = loginPage.Execute(w, map[string]any{"ClientName": name, "Hidden": hidden, "Error": msg})
	}
	if r.Method == http.MethodGet {
		render("")
		return
	}

	// POST: check password with lockout.
	a.mu.Lock()
	now := time.Now()
	if now.Before(a.lockedUntil) {
		a.mu.Unlock()
		render("Too many wrong attempts. Try again later.")
		return
	}
	ok := subtle.ConstantTimeCompare([]byte(p("password")), []byte(a.rc.Password)) == 1
	if !ok {
		cutoff := now.Add(-lockDuration)
		var recent []time.Time
		for _, t := range a.failures {
			if t.After(cutoff) {
				recent = append(recent, t)
			}
		}
		a.failures = append(recent, now)
		if len(a.failures) >= maxFailures {
			a.lockedUntil = now.Add(lockDuration)
			a.failures = nil
			log.Printf("authorize: locked for %s after repeated failures", lockDuration)
		}
		a.mu.Unlock()
		log.Printf("authorize: wrong password from %s", r.RemoteAddr)
		time.Sleep(time.Second)
		render("Wrong password.")
		return
	}
	a.failures = nil
	code := randToken()
	a.codes[hashOf(code)] = codeRec{ClientID: clientID, RedirectURI: redirectURI, Challenge: p("code_challenge"), Expires: now.Add(codeTTL)}
	a.mu.Unlock()
	log.Printf("authorize: granted to client %s", clientID)

	u, _ := url.Parse(redirectURI)
	q := u.Query()
	q.Set("code", code)
	if s := p("state"); s != "" {
		q.Set("state", s)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusFound)
}

// clientAuth checks client credentials for the token endpoint.
func (a *authServer) clientAuth(r *http.Request) (string, *clientRec, bool) {
	id, secret, hasBasic := r.BasicAuth()
	if !hasBasic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	} else {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	}
	a.mu.Lock()
	c := a.st.Clients[id]
	a.mu.Unlock()
	if c == nil {
		return id, nil, false
	}
	if c.SecretHash != "" {
		if subtle.ConstantTimeCompare([]byte(hashOf(secret)), []byte(c.SecretHash)) != 1 {
			return id, c, false
		}
	}
	return id, c, true
}

func (a *authServer) issueTokens(w http.ResponseWriter, clientID string) {
	access, refresh := randToken(), randToken()
	now := time.Now()
	a.mu.Lock()
	a.st.Access[hashOf(access)] = now.Add(accessTTL)
	a.st.Refresh[hashOf(refresh)] = &refreshRec{ClientID: clientID, Expires: now.Add(refreshTTL)}
	a.saveLocked()
	a.mu.Unlock()
	writeJSON(w, 200, map[string]any{
		"access_token":  access,
		"token_type":    "Bearer",
		"expires_in":    int(accessTTL.Seconds()),
		"refresh_token": refresh,
		"scope":         "freeagent",
	})
}

func (a *authServer) handleToken(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		oauthErr(w, 400, "invalid_request", "bad form")
		return
	}
	clientID, _, ok := a.clientAuth(r)
	if !ok {
		oauthErr(w, 401, "invalid_client", "unknown client or bad credentials")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		code, verifier := r.PostForm.Get("code"), r.PostForm.Get("code_verifier")
		a.mu.Lock()
		rec, found := a.codes[hashOf(code)]
		delete(a.codes, hashOf(code)) // single use
		for k, c := range a.codes {
			if time.Now().After(c.Expires) {
				delete(a.codes, k)
			}
		}
		a.mu.Unlock()
		if !found || time.Now().After(rec.Expires) || rec.ClientID != clientID {
			oauthErr(w, 400, "invalid_grant", "code invalid or expired")
			return
		}
		if ru := r.PostForm.Get("redirect_uri"); ru != "" && ru != rec.RedirectURI {
			oauthErr(w, 400, "invalid_grant", "redirect_uri mismatch")
			return
		}
		sum := sha256.Sum256([]byte(verifier))
		if verifier == "" || subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(rec.Challenge)) != 1 {
			oauthErr(w, 400, "invalid_grant", "PKCE verification failed")
			return
		}
		a.issueTokens(w, clientID)
	case "refresh_token":
		h := hashOf(r.PostForm.Get("refresh_token"))
		a.mu.Lock()
		rec := a.st.Refresh[h]
		valid := rec != nil && rec.ClientID == clientID && time.Now().Before(rec.Expires)
		if valid {
			delete(a.st.Refresh, h) // rotate
		}
		a.mu.Unlock()
		if !valid {
			oauthErr(w, 400, "invalid_grant", "refresh token invalid or expired")
			return
		}
		a.issueTokens(w, clientID)
	default:
		oauthErr(w, 400, "unsupported_grant_type", "")
	}
}

func (a *authServer) verifyToken(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
	a.mu.Lock()
	exp, ok := a.st.Access[hashOf(token)]
	a.mu.Unlock()
	if !ok || time.Now().After(exp) {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{Expiration: exp, UserID: "owner", Scopes: []string{"freeagent"}}, nil
}

// remoteHandler builds the full HTTP handler for remote mode.
func remoteHandler(a *authServer, server *mcp.Server) http.Handler {
	mux := http.NewServeMux()
	prm := auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
		Resource:               a.resourceURL(),
		AuthorizationServers:   []string{a.rc.PublicURL},
		BearerMethodsSupported: []string{"header"},
		ScopesSupported:        []string{"freeagent"},
		ResourceName:           "FreeAgent",
	})
	mux.Handle("/.well-known/oauth-protected-resource", prm)
	mux.Handle("/.well-known/oauth-protected-resource/mcp", prm)
	mux.HandleFunc("/.well-known/oauth-authorization-server", a.handleASMetadata)
	mux.HandleFunc("/register", a.handleRegister)
	mux.HandleFunc("/authorize", a.handleAuthorize)
	mux.HandleFunc("/token", a.handleToken)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "ok") })

	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, &mcp.StreamableHTTPOptions{Stateless: true})
	protect := auth.RequireBearerToken(a.verifyToken, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: a.rc.PublicURL + "/.well-known/oauth-protected-resource/mcp",
	})
	mux.Handle("/mcp", protect(mcpHandler))
	return logRequests(mux)
}

func logRequests(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			log.Printf("%s %s (%s)", r.Method, r.URL.Path, r.Header.Get("X-Forwarded-For"))
		}
		h.ServeHTTP(w, r)
	})
}

func runRemote(ctx context.Context, cfg Config, server *mcp.Server) error {
	rc, err := loadRemoteConfig(cfg)
	if err != nil {
		return err
	}
	a, err := newAuthServer(rc)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Addr:              rc.ListenAddr,
		Handler:           remoteHandler(a, server),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	log.Printf("listening on %s, public URL %s", rc.ListenAddr, rc.PublicURL)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// runHealth is used as the container health check.
func runHealth() error {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}
	if strings.HasPrefix(addr, ":") {
		addr = "127.0.0.1" + addr
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/healthz")
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

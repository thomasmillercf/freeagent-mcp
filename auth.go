package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
)

func oauthConfig(cfg Config) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     cfg.ClientID,
		ClientSecret: cfg.ClientSecret,
		Endpoint: oauth2.Endpoint{
			AuthURL:   cfg.BaseURL() + "/approve_app",
			TokenURL:  cfg.BaseURL() + "/token_endpoint",
			AuthStyle: oauth2.AuthStyleInParams,
		},
		RedirectURL: "http://localhost:" + cfg.RedirectPort + "/callback",
	}
}

// codeFromPaste extracts the auth code from a pasted redirect URL (checking
// the state) or accepts a bare code.
func codeFromPaste(s, wantState string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	if !strings.Contains(s, "code=") {
		return s, nil // bare code
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("couldn't parse that URL: %w", err)
	}
	q := u.Query()
	if e := q.Get("error"); e != "" {
		return "", fmt.Errorf("FreeAgent returned error: %s", e)
	}
	if q.Get("state") != wantState {
		return "", errors.New("that URL is from a different login attempt (state mismatch) — use the URL printed above")
	}
	return q.Get("code"), nil
}

func loadToken(path string) (*oauth2.Token, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("no saved FreeAgent login found at %s — run `freeagent-mcp login` first", path)
		}
		return nil, err
	}
	var tok oauth2.Token
	if err := json.Unmarshal(b, &tok); err != nil {
		return nil, fmt.Errorf("reading %s: %w", path, err)
	}
	return &tok, nil
}

func saveToken(path string, tok *oauth2.Token) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(tok, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// savingTokenSource refreshes tokens as needed and writes any new token to
// disk, so the refresh token survives restarts.
type savingTokenSource struct {
	mu   sync.Mutex
	src  oauth2.TokenSource
	path string
	last string
}

func (s *savingTokenSource) Token() (*oauth2.Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, err := s.src.Token()
	if err != nil {
		return nil, fmt.Errorf("refreshing FreeAgent token failed (try `freeagent-mcp login` again): %w", err)
	}
	if tok.AccessToken != s.last {
		s.last = tok.AccessToken
		if err := saveToken(s.path, tok); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not save refreshed token: %v\n", err)
		}
	}
	return tok, nil
}

// lazyTokenSource loads the saved token on first use, so the server can start
// (and list its tools) before the user has run `login`.
type lazyTokenSource struct {
	mu    sync.Mutex
	ctx   context.Context
	cfg   Config
	inner oauth2.TokenSource
}

func (l *lazyTokenSource) Token() (*oauth2.Token, error) {
	l.mu.Lock()
	if l.inner == nil {
		tok, err := loadToken(l.cfg.TokenPath)
		if err != nil {
			l.mu.Unlock()
			return nil, err
		}
		base := oauthConfig(l.cfg).TokenSource(l.ctx, tok)
		l.inner = &savingTokenSource{src: base, path: l.cfg.TokenPath, last: tok.AccessToken}
	}
	inner := l.inner
	l.mu.Unlock()
	return inner.Token()
}

func newTokenSource(ctx context.Context, cfg Config) oauth2.TokenSource {
	return &lazyTokenSource{ctx: ctx, cfg: cfg}
}

// runLogin performs the one-time browser login and saves the token.
func runLogin(ctx context.Context, cfg Config) error {
	oc := oauthConfig(cfg)

	stateBytes := make([]byte, 16)
	if _, err := rand.Read(stateBytes); err != nil {
		return err
	}
	state := hex.EncodeToString(stateBytes)

	codeCh := make(chan string, 1)
	errCh := make(chan error, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("state") != state {
			http.Error(w, "state mismatch", http.StatusBadRequest)
			errCh <- errors.New("state mismatch in OAuth callback")
			return
		}
		if e := q.Get("error"); e != "" {
			http.Error(w, "FreeAgent returned an error: "+e, http.StatusBadRequest)
			errCh <- fmt.Errorf("FreeAgent returned error: %s", e)
			return
		}
		fmt.Fprintln(w, "FreeAgent login complete. You can close this tab.")
		codeCh <- q.Get("code")
	})
	srv := &http.Server{Addr: "127.0.0.1:" + cfg.RedirectPort, Handler: mux}
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	defer srv.Shutdown(context.Background())

	// Fallback for remote machines: the browser can't reach our localhost
	// listener, so let the user paste the redirected URL (or just the code).
	go func() {
		sc := bufio.NewScanner(os.Stdin)
		for sc.Scan() {
			code, err := codeFromPaste(sc.Text(), state)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				continue
			}
			if code != "" {
				codeCh <- code
				return
			}
		}
	}()

	authURL := oc.AuthCodeURL(state)
	fmt.Println("Open this URL in your browser to log in to FreeAgent:")
	fmt.Println()
	fmt.Println("  " + authURL)
	fmt.Println()
	fmt.Println("After you click Approve, your browser goes to a localhost page.")
	fmt.Println("If that page fails to load (e.g. this is a remote machine), copy the")
	fmt.Println("full URL from the address bar, paste it here and press Enter:")
	_ = exec.Command("xdg-open", authURL).Start()

	var code string
	select {
	case code = <-codeCh:
	case err := <-errCh:
		return err
	case <-time.After(5 * time.Minute):
		return errors.New("timed out waiting for login")
	case <-ctx.Done():
		return ctx.Err()
	}

	tok, err := oc.Exchange(ctx, code)
	if err != nil {
		return fmt.Errorf("exchanging code for token: %w", err)
	}
	if err := saveToken(cfg.TokenPath, tok); err != nil {
		return err
	}
	fmt.Println("Saved token to", cfg.TokenPath)
	return nil
}

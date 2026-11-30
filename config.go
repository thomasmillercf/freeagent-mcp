package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/joho/godotenv"
)

// Config holds everything the server needs to talk to FreeAgent.
type Config struct {
	ClientID     string
	ClientSecret string
	Sandbox      bool
	TokenPath    string
	RedirectPort string
}

// BaseURL is the root of the FreeAgent v2 API (production or sandbox).
func (c Config) BaseURL() string {
	if c.Sandbox {
		return "https://api.sandbox.freeagent.com/v2"
	}
	return "https://api.freeagent.com/v2"
}

// loadConfig reads settings from the environment, falling back to a .env file
// next to the binary and then in the current directory. Real environment
// variables always win over .env values.
func loadConfig() (Config, error) {
	if exe, err := os.Executable(); err == nil {
		_ = godotenv.Load(filepath.Join(filepath.Dir(exe), ".env"))
	}
	_ = godotenv.Load(".env")

	cfg := Config{
		ClientID:     os.Getenv("FREEAGENT_CLIENT_ID"),
		ClientSecret: os.Getenv("FREEAGENT_CLIENT_SECRET"),
		Sandbox:      os.Getenv("FREEAGENT_SANDBOX") == "true",
		TokenPath:    os.Getenv("FREEAGENT_TOKEN_PATH"),
		RedirectPort: os.Getenv("FREEAGENT_REDIRECT_PORT"),
	}
	if cfg.ClientID == "" || cfg.ClientSecret == "" {
		return cfg, fmt.Errorf("FREEAGENT_CLIENT_ID and FREEAGENT_CLIENT_SECRET must be set (in the environment or a .env file)")
	}
	if cfg.RedirectPort == "" {
		cfg.RedirectPort = "8765"
	}
	if cfg.TokenPath == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return cfg, err
		}
		name := "token.json"
		if cfg.Sandbox {
			name = "token.sandbox.json"
		}
		cfg.TokenPath = filepath.Join(dir, "freeagent-mcp", name)
	}
	return cfg, nil
}

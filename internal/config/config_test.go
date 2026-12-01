package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func env(kv map[string]string) func(string) string {
	return func(k string) string { return kv[k] }
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(env(map[string]string{"RCODEZERO_API_TOKEN": " token\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.APIToken != "token" || cfg.BaseURL != "https://my.rcodezero.at" || cfg.DefaultTTL != 300 || cfg.DryRun ||
		cfg.WebhookAddr != "localhost:8888" || cfg.HealthAddr != ":8080" || cfg.LogLevel != "info" || cfg.LogFormat != "text" {
		t.Errorf("unexpected defaults: %+v", cfg)
	}
	if cfg.DomainFilter.IsConfigured() || !cfg.DomainFilter.Match("anything.example") {
		t.Error("the default domain filter must match everything")
	}
}

func TestLoadTokenFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(file, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(env(map[string]string{"RCODEZERO_API_TOKEN_FILE": file}))
	if err != nil || cfg.APIToken != "from-file" {
		t.Errorf("got token %v, err %v", cfg, err)
	}
}

func TestLoadDomainFilters(t *testing.T) {
	cfg, err := Load(env(map[string]string{
		"RCODEZERO_API_TOKEN": "t",
		"DOMAIN_FILTER":       "example.com, example.org",
		"EXCLUDE_DOMAINS":     "internal.example.com",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{
		"example.com": true, "www.example.org": true, "a.internal.example.com": false, "example.net": false,
	} {
		if got := cfg.DomainFilter.Match(name); got != want {
			t.Errorf("Match(%q) = %v, want %v", name, got, want)
		}
	}

	cfg, err = Load(env(map[string]string{
		"RCODEZERO_API_TOKEN":           "t",
		"DOMAIN_FILTER":                 "ignored.example",
		"REGEX_DOMAIN_FILTER":           `\.example\.com$`,
		"REGEX_DOMAIN_FILTER_EXCLUSION": `^test\.`,
	}))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"www.example.com": true, "test.example.com": false, "ignored.example": false} {
		if got := cfg.DomainFilter.Match(name); got != want {
			t.Errorf("regex Match(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestLoadReportsAllErrors(t *testing.T) {
	_, err := Load(env(map[string]string{
		"DEFAULT_TTL": "5", "DRY_RUN": "maybe", "LOG_FORMAT": "xml", "RCODEZERO_API_TIMEOUT": "soon", "REGEX_DOMAIN_FILTER": "(",
	}))
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{"RCODEZERO_API_TOKEN", "DEFAULT_TTL", "DRY_RUN", "LOG_FORMAT", "RCODEZERO_API_TIMEOUT", "REGEX_DOMAIN_FILTER"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}

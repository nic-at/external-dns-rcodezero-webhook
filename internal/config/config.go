// Package config reads the webhook configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/external-dns/endpoint"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/provider"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
)

// Config is the complete configuration of the webhook.
type Config struct {
	APIToken string
	BaseURL  string

	DomainFilter *endpoint.DomainFilter
	DefaultTTL   int64
	DryRun       bool

	WebhookAddr string
	HealthAddr  string

	APITimeout time.Duration

	LogLevel  string
	LogFormat string
}

// Load reads the configuration using getenv, which is os.Getenv outside of tests.
func Load(getenv func(string) string) (*Config, error) {
	cfg := &Config{
		BaseURL:     value(getenv, "RCODEZERO_BASE_URL", rcodezero.DefaultBaseURL),
		WebhookAddr: value(getenv, "WEBHOOK_LISTEN_ADDRESS", "localhost:8888"),
		HealthAddr:  value(getenv, "HEALTH_LISTEN_ADDRESS", ":8080"),
		LogLevel:    value(getenv, "LOG_LEVEL", "info"),
		LogFormat:   value(getenv, "LOG_FORMAT", "text"),
	}
	var errs []error

	cfg.APIToken = strings.TrimSpace(getenv("RCODEZERO_API_TOKEN"))
	if file := getenv("RCODEZERO_API_TOKEN_FILE"); cfg.APIToken == "" && file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			errs = append(errs, fmt.Errorf("RCODEZERO_API_TOKEN_FILE: %w", err))
		}
		cfg.APIToken = strings.TrimSpace(string(raw))
	}
	if cfg.APIToken == "" && len(errs) == 0 {
		errs = append(errs, errors.New("RCODEZERO_API_TOKEN or RCODEZERO_API_TOKEN_FILE must be set"))
	}

	var err error
	if cfg.DefaultTTL, err = strconv.ParseInt(value(getenv, "DEFAULT_TTL", strconv.Itoa(provider.DefaultTTL)), 10, 32); err != nil || cfg.DefaultTTL < rcodezero.MinTTL {
		errs = append(errs, fmt.Errorf("DEFAULT_TTL must be a number of seconds, at least %d", rcodezero.MinTTL))
	}
	if cfg.DryRun, err = strconv.ParseBool(value(getenv, "DRY_RUN", "false")); err != nil {
		errs = append(errs, errors.New("DRY_RUN must be true or false"))
	}
	if cfg.APITimeout, err = time.ParseDuration(value(getenv, "RCODEZERO_API_TIMEOUT", "30s")); err != nil || cfg.APITimeout <= 0 {
		errs = append(errs, errors.New("RCODEZERO_API_TIMEOUT must be a positive duration such as 30s"))
	}
	if cfg.LogFormat != "text" && cfg.LogFormat != "json" {
		errs = append(errs, errors.New("LOG_FORMAT must be text or json"))
	}

	if cfg.DomainFilter, err = domainFilter(getenv); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	return cfg, nil
}

// domainFilter builds the filter the same way external-dns does: the regex
// options take precedence over the plain lists.
func domainFilter(getenv func(string) string) (*endpoint.DomainFilter, error) {
	include, exclude := getenv("REGEX_DOMAIN_FILTER"), getenv("REGEX_DOMAIN_FILTER_EXCLUSION")
	if include == "" && exclude == "" {
		return endpoint.NewDomainFilterWithExclusions(list(getenv("DOMAIN_FILTER")), list(getenv("EXCLUDE_DOMAINS"))), nil
	}
	includeRe, err := regexp.Compile(include)
	if err != nil {
		return nil, fmt.Errorf("REGEX_DOMAIN_FILTER: %w", err)
	}
	var excludeRe *regexp.Regexp
	if exclude != "" {
		if excludeRe, err = regexp.Compile(exclude); err != nil {
			return nil, fmt.Errorf("REGEX_DOMAIN_FILTER_EXCLUSION: %w", err)
		}
	}
	return endpoint.NewRegexDomainFilter(includeRe, excludeRe), nil
}

func value(getenv func(string) string, key, fallback string) string {
	if v := strings.TrimSpace(getenv(key)); v != "" {
		return v
	}
	return fallback
}

func list(s string) []string {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

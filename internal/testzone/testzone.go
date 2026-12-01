// Package testzone gives tests a zone of their own on the RcodeZero test system.
//
// Creating and deleting zones is only possible through this package: the
// client of internal/rcodezero, which the webhook uses, has no such calls.
// Zones are only ever created or deleted on the test system, and only if
// their name marks them as test zones (see IsTestZone).
package testzone

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
)

const (
	// BaseURL is the RcodeZero test system. Tests never talk to production.
	BaseURL = "https://my-test.rcodezero.at"

	// Prefix and Suffix mark zones that belong to tests. ".example" is
	// reserved (RFC 2606), so these names can never be real domains.
	Prefix = "extdns-test-"
	Suffix = ".example"

	// staleAfter is the age from which a test zone is taken for a leftover
	// of a run that could not clean up.
	staleAfter = 2 * time.Hour

	userAgent = "external-dns-rcodezero-webhook/test"
)

// Client is a client for the test system. Besides everything the webhook's
// client can do, it creates and deletes test zones.
type Client struct {
	*rcodezero.Client

	token string
	http  *http.Client
}

// NewClient returns a client for the test system, or skips the test if
// RCODEZERO_API_TOKEN is not set.
func NewClient(t *testing.T) *Client {
	t.Helper()
	token := os.Getenv("RCODEZERO_API_TOKEN")
	if token == "" {
		t.Skip("RCODEZERO_API_TOKEN is not set")
	}
	client, err := rcodezero.NewClient(BaseURL, token, rcodezero.WithUserAgent(userAgent))
	if err != nil {
		t.Fatal(err)
	}
	return &Client{Client: client, token: token, http: &http.Client{Timeout: 30 * time.Second}}
}

// IsTestZone reports whether name is the name of a test zone: Prefix, one
// label and Suffix.
func IsTestZone(name string) bool {
	label, ok := strings.CutPrefix(name, Prefix)
	if !ok {
		return false
	}
	label, ok = strings.CutSuffix(label, Suffix)
	return ok && label != "" && !strings.Contains(label, ".")
}

// RandomName returns a new name for a test zone.
func RandomName() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return Prefix + hex.EncodeToString(b) + Suffix
}

// Create creates the zone and deletes it again when the test is over. An empty
// name stands for a random one. It returns the name of the zone.
func Create(t *testing.T, client *Client, name string) string {
	t.Helper()
	if name == "" {
		name = RandomName()
	}
	if !IsTestZone(name) {
		t.Fatalf("refusing to use %q as test zone: want %s<label>%s", name, Prefix, Suffix)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client.removeStale(ctx, t)

	if err := client.createZone(ctx, name); err != nil {
		t.Fatalf("create test zone: %v", err)
	}
	t.Logf("created test zone %s", name)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if err := client.deleteZone(ctx, name); err != nil {
			t.Errorf("delete test zone %s: %v", name, err)
		}
	})
	return name
}

// removeStale deletes test zones that earlier runs left behind.
func (c *Client) removeStale(ctx context.Context, t *testing.T) {
	zones, err := c.ListZones(ctx)
	if err != nil {
		t.Logf("looking for stale test zones: %v", err)
		return
	}
	for _, zone := range zones {
		if !IsTestZone(zone.Domain) {
			continue
		}
		created, err := time.Parse(time.RFC3339, zone.Created)
		if err != nil || time.Since(created) < staleAfter {
			continue
		}
		if err := c.deleteZone(ctx, zone.Domain); err != nil {
			t.Logf("delete stale test zone %s: %v", zone.Domain, err)
		} else {
			t.Logf("deleted stale test zone %s", zone.Domain)
		}
	}
}

// Put writes RRsets into a zone directly, the way a person or another tool
// would: without the provider and without ownership records. Names are
// relative to the zone, "@" is the zone itself.
func (c *Client) Put(ctx context.Context, zone string, rrsets ...rcodezero.RRSet) error {
	changes := make([]rcodezero.RRSetChange, 0, len(rrsets))
	for _, rrset := range rrsets {
		name := zone + "."
		if rrset.Name != "@" {
			name = rrset.Name + "." + name
		}
		changes = append(changes, rcodezero.RRSetChange{
			Name: name, Type: rrset.Type, TTL: rrset.TTL, ChangeType: rcodezero.ChangeTypeUpdate, Records: rrset.Records,
		})
	}
	return c.PatchRRSets(ctx, zone, changes)
}

// createZone adds a master zone. RcodeZero creates its SOA and NS records.
func (c *Client) createZone(ctx context.Context, name string) error {
	if !IsTestZone(name) {
		return fmt.Errorf("refusing to create %q: not a test zone", name)
	}
	body, err := json.Marshal(map[string]string{"domain": name, "type": "master"})
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, "/api/v2/zones", body)
}

// deleteZone removes a test zone with all its records.
func (c *Client) deleteZone(ctx context.Context, name string) error {
	if !IsTestZone(name) {
		return fmt.Errorf("refusing to delete %q: not a test zone", name)
	}
	return c.do(ctx, http.MethodDelete, "/api/v2/zones/"+url.PathEscape(name), nil)
}

func (c *Client) do(ctx context.Context, method, path string, body []byte) error {
	req, err := http.NewRequestWithContext(ctx, method, BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("%s %s: HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

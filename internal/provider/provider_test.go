package provider_test

// These tests run against the RcodeZero test system and need an API token for
// https://my-test.rcodezero.at in RCODEZERO_API_TOKEN. Every test creates a
// zone of its own and deletes it when it is done.

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/plan"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/provider"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/testzone"
)

var allTypes = []string{"A", "AAAA", "CNAME", "TXT", "SRV", "NS", "PTR", "MX", "NAPTR", "DNAME", "TLSA", "CAA"}

type env struct {
	t      *testing.T
	ctx    context.Context
	client *testzone.Client
	zone   string
}

func setup(t *testing.T) *env {
	t.Helper()
	client := testzone.NewClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	return &env{t: t, ctx: ctx, client: client, zone: testzone.Create(t, client, "")}
}

// provider returns a provider that is limited to the test zone, unless cfg
// says otherwise: the account has other zones, of other test runs for example.
func (e *env) provider(cfg provider.Config) *provider.Provider {
	if cfg.DomainFilter == nil {
		cfg.DomainFilter = endpoint.NewDomainFilter([]string{e.zone})
	}
	return provider.New(e.client, cfg)
}

func (e *env) name(label string) string { return label + "." + e.zone }

// sync does what one external-dns loop does: read, adjust, plan, apply.
// It returns the changes it applied.
func (e *env) sync(p *provider.Provider, desired []*endpoint.Endpoint) *plan.Changes {
	e.t.Helper()
	current, err := p.Records(e.ctx)
	if err != nil {
		e.t.Fatalf("Records: %v", err)
	}
	copies := make([]*endpoint.Endpoint, len(desired))
	for i, d := range desired {
		copies[i] = d.DeepCopy()
	}
	adjusted, err := p.AdjustEndpoints(copies)
	if err != nil {
		e.t.Fatalf("AdjustEndpoints: %v", err)
	}
	changes := (&plan.Plan{
		Current:        current,
		Desired:        adjusted,
		Policies:       []plan.Policy{&plan.SyncPolicy{}},
		ManagedRecords: allTypes,
	}).Calculate().Changes
	if err := p.ApplyChanges(e.ctx, changes); err != nil {
		e.t.Fatalf("ApplyChanges: %v", err)
	}
	return changes
}

func describe(c *plan.Changes) string {
	var b strings.Builder
	for kind, eps := range map[string][]*endpoint.Endpoint{"create": c.Create, "updateOld": c.UpdateOld, "updateNew": c.UpdateNew, "delete": c.Delete} {
		for _, ep := range eps {
			b.WriteString("\n  " + kind + ": " + fmt.Sprintf("%s ttl=%d", ep, ep.RecordTTL))
			for _, ps := range ep.ProviderSpecific {
				b.WriteString(" " + ps.Name + "=" + ps.Value)
			}
		}
	}
	return b.String()
}

// rrsets returns the record sets of the test zone by "name/TYPE", with names
// relative to the zone and "@" for the zone itself. The SOA and NS records
// RcodeZero creates with the zone are left out.
func (e *env) rrsets() map[string]rcodezero.RRSet {
	e.t.Helper()
	rrsets, err := e.client.ListRRSets(e.ctx, e.zone)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]rcodezero.RRSet{}
	for _, rrset := range rrsets {
		name := "@"
		if rrset.Name != e.zone+"." {
			name = strings.TrimSuffix(rrset.Name, "."+e.zone+".")
		} else if rrset.Type == "SOA" || rrset.Type == "NS" {
			continue
		}
		out[name+"/"+rrset.Type] = rrset
	}
	return out
}

func contents(rrset rcodezero.RRSet) string {
	var c []string
	for _, r := range rrset.Records {
		// The disabled flag is part of the result: a comparison of two
		// states then also fails if a record was only enabled or disabled
		// and its content stayed the same.
		if r.Disabled {
			c = append(c, r.Content+" (disabled)")
		} else {
			c = append(c, r.Content)
		}
	}
	sort.Strings(c) // the API does not keep the order
	return strings.Join(c, " | ")
}

// TestLifecycle creates, re-syncs, updates and deletes one record set of every
// supported type, written the way users and external-dns sources write them.
func TestLifecycle(t *testing.T) {
	e := setup(t)
	p := e.provider(provider.Config{})
	long := strings.Repeat("0123456789", 60)

	ep := func(label, recordType string, ttl int64, targets ...string) *endpoint.Endpoint {
		return &endpoint.Endpoint{DNSName: e.name(label), RecordType: recordType, RecordTTL: endpoint.TTL(ttl), Targets: targets}
	}
	desired := []*endpoint.Endpoint{
		ep("a", "A", 0, "192.0.2.1", "192.0.2.2"),
		ep("a", "AAAA", 600, "2001:0DB8:0000:0000:0000:0000:0000:0001"),
		ep("Mixed-Case", "A", 120, "192.0.2.3"),
		ep("low-ttl", "A", 1, "192.0.2.4"),
		ep("*.wild", "A", 300, "192.0.2.5"),
		ep("cname", "CNAME", 300, "Target.Example.com"),
		ep("cname-dot", "CNAME", 300, "target.example.com."),
		// The webhook only writes an ALIAS on the zone apex: the annotation has no effect.
		ep("alias", "CNAME", 300, "target.example.com").WithProviderSpecific("alias", "true"),
		ep("txt", "TXT", 300, "v=spf1 include:example.com -all", `"quoted by the user"`),
		ep("txt-special", "TXT", 300, `semi;colon "quotes" back\slash ümlaut`),
		ep("txt-long", "TXT", 300, long),
		ep("registry", "TXT", 300, `"heritage=external-dns,external-dns/owner=test,external-dns/resource=service/default/x"`),
		ep("mx", "MX", 300, "10 mail.example.com", "20 Mail2.example.com."),
		ep("_sip._tcp", "SRV", 300, "10 5 5060 sip.example.com."),
		ep("ns", "NS", 300, "ns1.example.com", "ns2.example.com."),
		ep("ptr", "PTR", 300, "host.example.com"),
		ep("naptr", "NAPTR", 300, `100 10 "u" "E2U+sip" "!^.*$!sip:info@example.com!" .`),
		ep("dname", "DNAME", 300, "other.example.com"),
		ep("_443._tcp", "TLSA", 300, "3 1 1 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"),
		ep("caa", "CAA", 300, `0 issue "letsencrypt.org"`),
		ep("ignored-property", "A", 300, "192.0.2.6").WithProviderSpecific("aws/weight", "10"),
		// A CNAME is not allowed on the zone apex and becomes an ALIAS.
		{DNSName: e.zone, RecordType: "CNAME", RecordTTL: 300, Targets: []string{"apex-target.example.com"}},
	}

	created := e.sync(p, desired)
	if len(created.Create) != len(desired) || len(created.UpdateNew)+len(created.Delete) != 0 {
		t.Fatalf("first sync: want %d creations only, got:%s", len(desired), describe(created))
	}

	rrsets := e.rrsets()
	for key, want := range map[string]struct {
		ttl     int64
		content string
	}{
		"a/A":                {300, "192.0.2.1 | 192.0.2.2"},
		"a/AAAA":             {600, "2001:db8::1"},
		"mixed-case/A":       {120, "192.0.2.3"},
		"low-ttl/A":          {60, "192.0.2.4"},
		"*.wild/A":           {300, "192.0.2.5"},
		"cname/CNAME":        {300, "target.example.com."},
		"cname-dot/CNAME":    {300, "target.example.com."},
		"alias/CNAME":        {300, "target.example.com."},
		"txt/TXT":            {300, `"quoted by the user" | "v=spf1 include:example.com -all"`},
		"txt-special/TXT":    {300, `"semi;colon \"quotes\" back\\slash \195\188mlaut"`},
		"txt-long/TXT":       {300, `"` + long[:255] + `" "` + long[255:510] + `" "` + long[510:] + `"`},
		"mx/MX":              {300, "10 mail.example.com. | 20 mail2.example.com."},
		"_sip._tcp/SRV":      {300, "10 5 5060 sip.example.com."},
		"ns/NS":              {300, "ns1.example.com. | ns2.example.com."},
		"ptr/PTR":            {300, "host.example.com."},
		"dname/DNAME":        {300, "other.example.com."},
		"ignored-property/A": {300, "192.0.2.6"},
		"@/ALIAS":            {300, "apex-target.example.com."},
	} {
		got, ok := rrsets[key]
		if !ok {
			t.Errorf("%s: not found in the zone", key)
			continue
		}
		if got.TTL != want.ttl || contents(got) != want.content {
			t.Errorf("%s: got ttl %d content %s, want ttl %d content %s", key, got.TTL, contents(got), want.ttl, want.content)
		}
	}
	if len(rrsets) != len(desired) {
		t.Errorf("zone has %d record sets, want %d", len(rrsets), len(desired))
	}

	// Nothing changed, so a second sync must not plan anything. A provider
	// that reports records differently than it accepts them would loop here.
	if again := e.sync(p, desired); again.HasChanges() {
		t.Fatalf("second sync is not a no-op:%s", describe(again))
	}

	// Change targets and a TTL, and the target of the ALIAS on the apex.
	desired[0] = ep("a", "A", 0, "192.0.2.2", "192.0.2.9")
	desired[1] = ep("a", "AAAA", 900, "2001:db8::1")
	desired[8] = ep("txt", "TXT", 300, "v=spf1 -all")
	desired[len(desired)-1] = &endpoint.Endpoint{DNSName: e.zone, RecordType: "CNAME", RecordTTL: 300, Targets: []string{"other-target.example.com"}}
	updated := e.sync(p, desired)
	if len(updated.UpdateNew) != 4 || len(updated.Create)+len(updated.Delete) != 0 {
		t.Fatalf("update sync: want 4 updates only, got:%s", describe(updated))
	}
	rrsets = e.rrsets()
	for key, want := range map[string]string{
		"a/A": "192.0.2.2 | 192.0.2.9", "txt/TXT": `"v=spf1 -all"`, "@/ALIAS": "other-target.example.com.",
	} {
		if got := contents(rrsets[key]); got != want {
			t.Errorf("after update %s: got %q, want %q", key, got, want)
		}
	}
	if rrsets["a/AAAA"].TTL != 900 {
		t.Errorf("after update a/AAAA: ttl %d, want 900", rrsets["a/AAAA"].TTL)
	}
	if len(rrsets) != len(desired) {
		t.Errorf("after update: zone has %d record sets, want %d", len(rrsets), len(desired))
	}
	if again := e.sync(p, desired); again.HasChanges() {
		t.Fatalf("sync after update is not a no-op:%s", describe(again))
	}

	// Replace A and AAAA of one name by a CNAME: needs deletions before the creation.
	desired = append(desired[2:], ep("a", "CNAME", 300, "target.example.com"))
	if swapped := e.sync(p, desired); len(swapped.Delete) != 2 || len(swapped.Create) != 1 {
		t.Fatalf("type swap: want 2 deletions and 1 creation, got:%s", describe(swapped))
	}

	deleted := e.sync(p, nil)
	if len(deleted.Delete) != len(desired) {
		t.Fatalf("delete sync: want %d deletions, got:%s", len(desired), describe(deleted))
	}
	if left := e.rrsets(); len(left) != 0 {
		t.Errorf("%d record sets left after deleting everything: %v", len(left), left)
	}

	// Deleting what is already gone must not fail, although the API rejects it.
	if err := p.ApplyChanges(e.ctx, deleted); err != nil {
		t.Errorf("repeated deletion: %v", err)
	}
}

func TestDryRunChangesNothing(t *testing.T) {
	e := setup(t)
	p := e.provider(provider.Config{DryRun: true})
	changes := e.sync(p, []*endpoint.Endpoint{endpoint.NewEndpoint(e.name("dry"), "A", "192.0.2.1")})
	if len(changes.Create) != 1 {
		t.Fatalf("want 1 planned creation, got:%s", describe(changes))
	}
	if got := e.rrsets(); len(got) != 0 {
		t.Errorf("dry run created records: %v", got)
	}
}

func TestDomainFilter(t *testing.T) {
	e := setup(t)
	inside, outside := "in."+e.zone, "out."+e.zone
	p := e.provider(provider.Config{DomainFilter: endpoint.NewDomainFilter([]string{inside})})

	err := p.ApplyChanges(e.ctx, &plan.Changes{Create: []*endpoint.Endpoint{
		endpoint.NewEndpoint("www."+inside, "A", "192.0.2.1"),
		endpoint.NewEndpoint("www."+outside, "A", "192.0.2.2"),
		endpoint.NewEndpoint("www.not-my-zone.example", "A", "192.0.2.3"),
	}})
	if err != nil {
		t.Fatalf("ApplyChanges: %v", err)
	}
	got := e.rrsets()
	if _, ok := got["www.in/A"]; !ok || len(got) != 1 {
		t.Errorf("want only www.in/A to be created, got %v", got)
	}

	// A provider without that filter adds a record the filtered one must not report.
	all := e.provider(provider.Config{})
	if err := all.ApplyChanges(e.ctx, &plan.Changes{Create: []*endpoint.Endpoint{endpoint.NewEndpoint("www."+outside, "A", "192.0.2.2")}}); err != nil {
		t.Fatal(err)
	}
	records, err := p.Records(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 || records[0].DNSName != "www."+inside {
		t.Errorf("Records with filter %s returned %v", inside, records)
	}
}

func TestInvalidTokenIsReported(t *testing.T) {
	e := setup(t)
	client, err := rcodezero.NewClient(testzone.BaseURL, "invalid-token")
	if err != nil {
		t.Fatal(err)
	}
	_, err = provider.New(client, provider.Config{}).Records(e.ctx)
	if err == nil || !strings.Contains(err.Error(), "401") {
		t.Errorf("want an HTTP 401 error, got %v", err)
	}
}

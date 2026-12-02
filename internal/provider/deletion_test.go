package provider_test

// These tests make sure that the webhook deletes and overwrites nothing but
// the records external-dns owns. Like the other tests in this package they
// run against the RcodeZero test system.

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/external-dns/endpoint"
	"sigs.k8s.io/external-dns/pkg/apis/externaldns"
	"sigs.k8s.io/external-dns/plan"
	"sigs.k8s.io/external-dns/registry"
	"sigs.k8s.io/external-dns/registry/txt"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/provider"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/testzone"
)

const ownerID = "test"

// ownerTXT is the content of an ownership record of external-dns.
func ownerTXT(owner string) string {
	return `"heritage=external-dns,external-dns/owner=` + owner + `,external-dns/resource=crd/default/x"`
}

func rrset(name, recordType string, contents ...string) rcodezero.RRSet {
	rs := rcodezero.RRSet{Name: name, Type: recordType, TTL: 300}
	for _, c := range contents {
		rs.Records = append(rs.Records, rcodezero.Record{Content: c})
	}
	return rs
}

// put writes RRsets into the zone without the provider, like a person would.
func (e *env) put(zone string, rrsets ...rcodezero.RRSet) {
	e.t.Helper()
	if err := e.client.Put(e.ctx, zone, rrsets...); err != nil {
		e.t.Fatalf("put records into %s: %v", zone, err)
	}
}

// state returns every RRset of zone but the SOA, whose serial changes with
// every change, as "name/TYPE" -> "ttl content | content". Unlike rrsets it
// includes the NS records of the zone itself.
func (e *env) state(zone string) map[string]string {
	e.t.Helper()
	rrsets, err := e.client.ListRRSets(e.ctx, zone)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]string{}
	for _, rrset := range rrsets {
		if rrset.Type == "SOA" {
			continue
		}
		name := "@"
		if rrset.Name != zone+"." {
			name = strings.TrimSuffix(rrset.Name, "."+zone+".")
		}
		out[name+"/"+rrset.Type] = fmt.Sprintf("%d %s", rrset.TTL, contents(rrset))
	}
	return out
}

// expectUnchanged fails if any RRset of before is missing or differs in now.
func expectUnchanged(t *testing.T, what string, before, now map[string]string) {
	t.Helper()
	for _, key := range slices.Sorted(maps.Keys(before)) {
		if now[key] != before[key] {
			t.Errorf("%s: %s changed: was %q, is %q", what, key, before[key], now[key])
		}
	}
}

// registrySync does what one external-dns loop with the TXT registry does.
func (e *env) registrySync(r registry.Registry, desired []*endpoint.Endpoint) *plan.Changes {
	e.t.Helper()
	current, err := r.Records(e.ctx)
	if err != nil {
		e.t.Fatalf("Records: %v", err)
	}
	copies := make([]*endpoint.Endpoint, len(desired))
	for i, d := range desired {
		copies[i] = d.DeepCopy()
	}
	adjusted, err := r.AdjustEndpoints(copies)
	if err != nil {
		e.t.Fatalf("AdjustEndpoints: %v", err)
	}
	changes := (&plan.Plan{
		Current:        current,
		Desired:        adjusted,
		Policies:       []plan.Policy{&plan.SyncPolicy{}},
		DomainFilter:   endpoint.MatchAllDomainFilters{r.GetDomainFilter()},
		ManagedRecords: allTypes,
		OwnerID:        r.OwnerID(),
	}).Calculate().Changes
	if err := r.ApplyChanges(e.ctx, changes); err != nil {
		e.t.Fatalf("ApplyChanges: %v", err)
	}
	return changes
}

// TestSyncKeepsRecordsItDoesNotOwn runs external-dns' planning with the TXT
// registry, as deployed, in a zone that has records of others, and checks
// that creating, updating and deleting its own records leaves those alone.
func TestSyncKeepsRecordsItDoesNotOwn(t *testing.T) {
	e := setup(t)
	excluded := "excluded." + e.zone
	p := e.provider(provider.Config{
		DomainFilter: endpoint.NewDomainFilterWithExclusions([]string{e.zone}, []string{excluded}),
	})
	r := e.txtRegistry(p)

	e.put(e.zone,
		// Made by hand: no ownership record.
		rrset("foreign", "A", "192.0.2.100"),
		// A name that has a record of someone else: external-dns must not
		// add its own records there either.
		rrset("taken", "TXT", `"made by hand"`),
		// Owned by another external-dns.
		rrset("theirs", "A", "192.0.2.101"),
		rrset("a._extdns.theirs", "TXT", ownerTXT("other-cluster")),
		// Looks like ours, but the domain filter excludes it.
		rrset("www.excluded", "A", "192.0.2.102"),
		rrset("a._extdns.www.excluded", "TXT", ownerTXT(ownerID)),
	)
	foreign := e.state(e.zone) // includes the NS records of the zone

	ep := func(label, recordType string, targets ...string) *endpoint.Endpoint {
		return endpoint.NewEndpointWithTTL(e.name(label), recordType, 300, targets...)
	}
	desired := []*endpoint.Endpoint{
		ep("www", "A", "192.0.2.1"),
		ep("app", "CNAME", "target.example.org"),
		// Attempts to take over names and records of others.
		ep("foreign", "A", "192.0.2.98"),
		ep("taken", "A", "192.0.2.97"),
		ep("theirs", "A", "192.0.2.99"),
		ep("www.excluded", "A", "192.0.2.96"),
	}

	t.Log("creating records")
	e.registrySync(r, desired)
	now := e.state(e.zone)
	expectUnchanged(t, "after creating", foreign, now)
	for key, want := range map[string]string{
		"www/A":     "300 192.0.2.1",
		"app/CNAME": "300 target.example.org.",
		"taken/A":   "",
	} {
		if now[key] != want {
			t.Errorf("after creating: %s is %q, want %q", key, now[key], want)
		}
	}
	for _, key := range []string{"a._extdns.www/TXT", "cname._extdns.app/TXT"} {
		if !strings.Contains(now[key], "external-dns/owner="+ownerID) {
			t.Errorf("after creating: ownership record %s is %q", key, now[key])
		}
	}

	// Someone adds records of other types to a name external-dns manages.
	e.put(e.zone,
		rrset("www", "TXT", `"made by hand"`),
		rrset("www", "MX", "10 mail.example.org."),
	)
	now = e.state(e.zone)
	foreign["www/TXT"], foreign["www/MX"] = now["www/TXT"], now["www/MX"]

	t.Log("updating records")
	desired[0] = ep("www", "A", "192.0.2.2")
	e.registrySync(r, desired)
	now = e.state(e.zone)
	expectUnchanged(t, "after updating", foreign, now)
	if now["www/A"] != "300 192.0.2.2" {
		t.Errorf("after updating: www/A is %q, want %q", now["www/A"], "300 192.0.2.2")
	}

	t.Log("deleting records")
	deleted := e.registrySync(r, nil)
	if len(deleted.Delete) != 2 {
		t.Errorf("want 2 deletions (www/A, app/CNAME), got:%s", describe(deleted))
	}
	now = e.state(e.zone)
	expectUnchanged(t, "after deleting", foreign, now)
	for _, key := range slices.Sorted(maps.Keys(now)) {
		if _, ok := foreign[key]; !ok {
			t.Errorf("after deleting: %s is left over: %s", key, now[key])
		}
	}
}

// TestApplyChangesDeletesOnlyManagedNames hands the provider deletions it
// must refuse, as a misconfigured or buggy external-dns could, and checks
// that only the one for a managed name is carried out.
func TestApplyChangesDeletesOnlyManagedNames(t *testing.T) {
	e := setup(t)
	other := testzone.Create(t, e.client, "")
	excluded := "excluded." + e.zone
	p := e.provider(provider.Config{
		DomainFilter: endpoint.NewDomainFilterWithExclusions([]string{e.zone}, []string{excluded}),
	})

	e.put(e.zone,
		rrset("gone", "A", "192.0.2.1"),
		rrset("www.excluded", "A", "192.0.2.2"),
		rrset("www", "A", "192.0.2.3"),
	)
	e.put(other, rrset("www", "A", "192.0.2.4"))
	before, beforeOther := e.state(e.zone), e.state(other)

	err := p.ApplyChanges(e.ctx, &plan.Changes{Delete: []*endpoint.Endpoint{
		// The only deletion to carry out.
		endpoint.NewEndpoint(e.name("gone"), "A", "192.0.2.1"),
		// Excluded by the domain filter.
		endpoint.NewEndpoint("www."+excluded, "A", "192.0.2.2"),
		// In a zone of the account the provider does not manage.
		endpoint.NewEndpoint("www."+other, "A", "192.0.2.4"),
		// In no zone of the account.
		endpoint.NewEndpoint("www.not-my-zone.example", "A", "192.0.2.5"),
		// Does not exist: must neither fail nor touch the A record of the name.
		endpoint.NewEndpoint(e.name("www"), "AAAA", "2001:db8::1"),
		endpoint.NewEndpoint(e.name("missing"), "A", "192.0.2.6"),
	}})
	if err != nil {
		t.Fatalf("ApplyChanges: %v", err)
	}

	delete(before, "gone/A")
	now := e.state(e.zone)
	expectUnchanged(t, e.zone, before, now)
	if _, ok := now["gone/A"]; ok {
		t.Errorf("gone/A was not deleted")
	}
	if len(now) != len(before) {
		t.Errorf("zone has %d RRsets, want %d: %v", len(now), len(before), now)
	}
	expectUnchanged(t, other, beforeOther, e.state(other))
}

// apex returns the SOA and NS records of the zone itself. The serial of the
// SOA is left out: it changes with every change to the zone.
func (e *env) apex() (soa, ns string) {
	e.t.Helper()
	rrsets, err := e.client.ListRRSets(e.ctx, e.zone)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, rrset := range rrsets {
		if rrset.Name != e.zone+"." {
			continue
		}
		switch rrset.Type {
		case "SOA":
			for _, r := range rrset.Records {
				fields := strings.Fields(r.Content)
				if len(fields) == 7 {
					fields[2] = "<serial>"
				}
				soa = fmt.Sprintf("%d %s", rrset.TTL, strings.Join(fields, " "))
			}
		case "NS":
			ns = fmt.Sprintf("%d %s", rrset.TTL, contents(rrset))
		}
	}
	if soa == "" || ns == "" {
		e.t.Fatalf("zone %s has no SOA or NS records: %v", e.zone, rrsets)
	}
	return soa, ns
}

// TestZoneSOAAndNSCannotBeChanged checks that the SOA and NS records of a zone,
// which RcodeZero maintains, can neither be created, updated nor deleted
// through the provider. A change to them must not block the other changes to
// the zone either, which RcodeZero applies all or nothing.
func TestZoneSOAAndNSCannotBeChanged(t *testing.T) {
	const soaContent = "ns1.example.org. hostmaster.example.org. 2026010101 3600 600 604800 300"
	apexEP := func(zone, recordType string, targets ...string) *endpoint.Endpoint {
		return endpoint.NewEndpointWithTTL(zone, recordType, 300, targets...)
	}

	for name, changes := range map[string]func(zone string, current *endpoint.Endpoint) *plan.Changes{
		"create NS": func(zone string, _ *endpoint.Endpoint) *plan.Changes {
			return &plan.Changes{Create: []*endpoint.Endpoint{apexEP(zone, "NS", "ns1.example.org", "ns2.example.org")}}
		},
		"update NS": func(zone string, current *endpoint.Endpoint) *plan.Changes {
			return &plan.Changes{
				UpdateOld: []*endpoint.Endpoint{current},
				UpdateNew: []*endpoint.Endpoint{apexEP(zone, "NS", "ns1.example.org")},
			}
		},
		"delete NS": func(_ string, current *endpoint.Endpoint) *plan.Changes {
			return &plan.Changes{Delete: []*endpoint.Endpoint{current}}
		},
		"create SOA": func(zone string, _ *endpoint.Endpoint) *plan.Changes {
			return &plan.Changes{Create: []*endpoint.Endpoint{apexEP(zone, "SOA", soaContent)}}
		},
		"update SOA": func(zone string, _ *endpoint.Endpoint) *plan.Changes {
			return &plan.Changes{
				UpdateOld: []*endpoint.Endpoint{apexEP(zone, "SOA", soaContent)},
				UpdateNew: []*endpoint.Endpoint{apexEP(zone, "SOA", soaContent)},
			}
		},
		"delete SOA": func(zone string, _ *endpoint.Endpoint) *plan.Changes {
			return &plan.Changes{Delete: []*endpoint.Endpoint{apexEP(zone, "SOA", soaContent)}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			p := e.provider(provider.Config{})
			soaBefore, nsBefore := e.apex()
			nsTargets := strings.Split(strings.SplitN(nsBefore, " ", 2)[1], " | ")
			c := changes(e.zone, apexEP(e.zone, "NS", nsTargets...))
			// A change that has to go through alongside.
			c.Create = append(c.Create, endpoint.NewEndpoint(e.name("www"), "A", "192.0.2.1"))

			if err := p.ApplyChanges(e.ctx, c); err != nil {
				t.Errorf("ApplyChanges: %v", err)
			}
			soa, ns := e.apex()
			if soa != soaBefore {
				t.Errorf("SOA changed: was %q, is %q", soaBefore, soa)
			}
			if ns != nsBefore {
				t.Errorf("NS of the zone changed: was %q, is %q", nsBefore, ns)
			}
			if got := e.state(e.zone)["www/A"]; got != "300 192.0.2.1" {
				t.Errorf("the other change was not applied: www/A is %q", got)
			}
		})
	}
}

// TestSyncCannotTakeOverZoneNS checks the way a user would get there: a
// DNSEndpoint with NS records for the zone itself, which external-dns plans
// as a creation because the provider does not report the existing ones.
func TestSyncCannotTakeOverZoneNS(t *testing.T) {
	e := setup(t)
	p := e.provider(provider.Config{})
	r := e.txtRegistry(p)
	soaBefore, nsBefore := e.apex()

	desired := []*endpoint.Endpoint{
		endpoint.NewEndpointWithTTL(e.zone, "NS", 300, "ns1.example.org", "ns2.example.org"),
		endpoint.NewEndpointWithTTL(e.name("www"), "A", 300, "192.0.2.1"),
	}
	for i := range 2 {
		e.registrySync(r, desired)
		soa, ns := e.apex()
		if soa != soaBefore {
			t.Errorf("sync %d: SOA changed: was %q, is %q", i+1, soaBefore, soa)
		}
		if ns != nsBefore {
			t.Errorf("sync %d: NS of the zone changed: was %q, is %q", i+1, nsBefore, ns)
		}
	}
	if got := e.state(e.zone)["www/A"]; got != "300 192.0.2.1" {
		t.Errorf("www/A is %q, want it created", got)
	}
}

func disabled(content string) rcodezero.Record {
	return rcodezero.Record{Content: content, Disabled: true}
}
func enabled(content string) rcodezero.Record { return rcodezero.Record{Content: content} }

func rrsetOf(name, recordType string, records ...rcodezero.Record) rcodezero.RRSet {
	return rcodezero.RRSet{Name: name, Type: recordType, TTL: 300, Records: records}
}

func (e *env) txtRegistry(p *provider.Provider) registry.Registry {
	e.t.Helper()
	r, err := txt.New(&externaldns.Config{
		TXTOwnerID:            ownerID,
		TXTPrefix:             "%{record_type}._extdns.",
		ManagedDNSRecordTypes: allTypes,
	}, p)
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

// TestCreateDoesNotOverwriteRecordsAddedMeanwhile covers a record set that
// someone creates after external-dns read the records and before it applies
// its changes: the creation must fail instead of overwriting it, and the next
// run must leave it alone and apply the rest.
func TestCreateDoesNotOverwriteRecordsAddedMeanwhile(t *testing.T) {
	e := setup(t)
	p := e.provider(provider.Config{})
	r := e.txtRegistry(p)
	desired := []*endpoint.Endpoint{
		endpoint.NewEndpointWithTTL(e.name("www"), "A", 300, "192.0.2.1"),
		endpoint.NewEndpointWithTTL(e.name("app"), "A", 300, "192.0.2.2"),
	}

	current, err := r.Records(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	adjusted, err := r.AdjustEndpoints(desired)
	if err != nil {
		t.Fatal(err)
	}
	changes := (&plan.Plan{
		Current: current, Desired: adjusted, Policies: []plan.Policy{&plan.SyncPolicy{}},
		DomainFilter: endpoint.MatchAllDomainFilters{r.GetDomainFilter()}, ManagedRecords: allTypes, OwnerID: ownerID,
	}).Calculate().Changes
	if len(changes.Create) != 2 {
		t.Fatalf("want 2 creations, got:%s", describe(changes))
	}

	// Someone is faster.
	e.put(e.zone, rrset("www", "A", "192.0.2.100"))
	foreign := e.state(e.zone)

	if err := r.ApplyChanges(e.ctx, changes); err == nil {
		t.Errorf("ApplyChanges overwrote or ignored the record set created meanwhile without an error")
	}
	expectUnchanged(t, "after the failed creation", foreign, e.state(e.zone))

	// The next run sees the record set and creates only the other one.
	e.registrySync(r, desired)
	now := e.state(e.zone)
	expectUnchanged(t, "after the next run", foreign, now)
	if now["app/A"] != "300 192.0.2.2" {
		t.Errorf("app/A is %q, want it created", now["app/A"])
	}
}

// TestDisabledRecordsOfOthersAreLeftAlone checks that record sets of others
// with disabled records are neither overwritten nor joined by records of
// external-dns, also when all their records are disabled.
func TestDisabledRecordsOfOthersAreLeftAlone(t *testing.T) {
	e := setup(t)
	p := e.provider(provider.Config{})
	r := e.txtRegistry(p)

	e.put(e.zone,
		rrsetOf("off", "A", disabled("192.0.2.100"), disabled("192.0.2.101")),
		rrsetOf("half", "A", enabled("192.0.2.102"), disabled("192.0.2.103")),
	)
	foreign := e.state(e.zone)
	if !strings.Contains(foreign["off/A"], "(disabled)") {
		t.Fatalf("the API did not store the records as disabled: %v", foreign)
	}

	desired := []*endpoint.Endpoint{
		endpoint.NewEndpointWithTTL(e.name("off"), "A", 300, "192.0.2.1"),
		endpoint.NewEndpointWithTTL(e.name("off"), "AAAA", 300, "2001:db8::1"),
		endpoint.NewEndpointWithTTL(e.name("half"), "A", 300, "192.0.2.102", "192.0.2.103"),
		endpoint.NewEndpointWithTTL(e.name("www"), "A", 300, "192.0.2.3"),
	}
	for i := range 2 {
		e.registrySync(r, desired)
		now := e.state(e.zone)
		expectUnchanged(t, fmt.Sprintf("sync %d", i+1), foreign, now)
		if _, ok := now["off/AAAA"]; ok {
			t.Errorf("sync %d: off/AAAA was added next to records of others", i+1)
		}
		if now["www/A"] != "300 192.0.2.3" {
			t.Errorf("sync %d: www/A is %q, want it created", i+1, now["www/A"])
		}
	}
}

// TestDisabledRecordsOfExternalDNSConverge checks that records someone
// disables in record sets external-dns owns are enabled again if they are
// wanted and removed if not, in one run and without updating forever.
func TestDisabledRecordsOfExternalDNSConverge(t *testing.T) {
	e := setup(t)
	p := e.provider(provider.Config{})
	r := e.txtRegistry(p)
	desired := []*endpoint.Endpoint{
		endpoint.NewEndpointWithTTL(e.name("www"), "A", 300, "192.0.2.1", "192.0.2.2"),
		endpoint.NewEndpointWithTTL(e.name("app"), "A", 300, "192.0.2.3"),
	}
	e.registrySync(r, desired)

	e.put(e.zone,
		rrsetOf("www", "A", enabled("192.0.2.1"), disabled("192.0.2.2"), disabled("192.0.2.9")),
		rrsetOf("app", "A", disabled("192.0.2.3")),
	)
	fixed := e.registrySync(r, desired)
	if len(fixed.UpdateNew) != 2 || len(fixed.Create)+len(fixed.Delete) != 0 {
		t.Errorf("want 2 updates, got:%s", describe(fixed))
	}
	now := e.state(e.zone)
	for key, want := range map[string]string{
		"www/A": "300 192.0.2.1 | 192.0.2.2",
		"app/A": "300 192.0.2.3",
	} {
		if now[key] != want {
			t.Errorf("%s is %q, want %q", key, now[key], want)
		}
	}
	if again := e.registrySync(r, desired); again.HasChanges() {
		t.Errorf("sync after the fix is not a no-op:%s", describe(again))
	}
}

// TestAliasOfOthersIsLeftAlone checks that an ALIAS made by hand, on and
// below the zone apex, is neither overwritten nor joined by records of
// external-dns, and does not keep the other changes to the zone from being
// applied.
func TestAliasOfOthersIsLeftAlone(t *testing.T) {
	e := setup(t)
	p := e.provider(provider.Config{})
	r := e.txtRegistry(p)

	e.put(e.zone,
		rrset("@", "ALIAS", "by-hand.example.org."),
		rrset("al", "ALIAS", "by-hand.example.org."),
		rrset("al2", "ALIAS", "by-hand.example.org."),
	)
	foreign := e.state(e.zone)

	desired := []*endpoint.Endpoint{
		endpoint.NewEndpointWithTTL(e.zone, "CNAME", 300, "ours.example.org"),
		endpoint.NewEndpointWithTTL(e.zone, "A", 300, "192.0.2.1"),
		endpoint.NewEndpointWithTTL(e.name("al"), "A", 300, "192.0.2.2"),
		endpoint.NewEndpointWithTTL(e.name("al2"), "CNAME", 300, "ours.example.org"),
		endpoint.NewEndpointWithTTL(e.name("www"), "A", 300, "192.0.2.3"),
	}
	for i := range 2 {
		e.registrySync(r, desired)
		now := e.state(e.zone)
		expectUnchanged(t, fmt.Sprintf("sync %d", i+1), foreign, now)
		for _, key := range []string{"@/A", "al/A", "al2/CNAME"} {
			if _, ok := now[key]; ok {
				t.Errorf("sync %d: %s was added next to an ALIAS of others", i+1, key)
			}
		}
		if now["www/A"] != "300 192.0.2.3" {
			t.Errorf("sync %d: www/A is %q, want it created", i+1, now["www/A"])
		}
	}
}

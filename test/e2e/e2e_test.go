//go:build e2e

// Package e2e tests the webhook together with a real external-dns in a
// Kubernetes cluster and the RcodeZero test system. scripts/e2e/run.sh deploys
// both and sets the environment these tests read.
package e2e

import (
	"context"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nic-at/external-dns-rcodezero-webhook/internal/rcodezero"
	"github.com/nic-at/external-dns-rcodezero-webhook/internal/testzone"
)

const (
	// Authoritative name servers of the test system.
	nameServer1 = "sectest1-tst.rcode0.net:53"
	nameServer2 = "sectest2-tst.rcode0.net:53"

	timeout = 3 * time.Minute
)

type suite struct {
	t           *testing.T
	client      *testzone.Client
	domain      string // the zone of this run
	kubeContext string
	namespace   string
	deployment  string // the external-dns with the webhook

	// Set when a second external-dns with another provider runs next to the
	// one with the webhook. That one has a zone named like the test zone and
	// otherDomain, which only it has.
	otherDeployment string
	otherDomain     string
}

func mustEnv(t *testing.T, key string) string {
	t.Helper()
	v := os.Getenv(key)
	if v == "" {
		t.Fatalf("%s is not set; run the e2e tests with `make e2e`", key)
	}
	return v
}

func (s *suite) kubectl(stdin string, args ...string) string {
	s.t.Helper()
	cmd := exec.Command("kubectl", append([]string{"--context", s.kubeContext}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	if err != nil {
		s.t.Fatalf("kubectl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return string(out)
}

// records returns the record sets of the test zone as
// "name/TYPE" -> "ttl content, content", with names relative to the zone and
// "@" for the zone itself. The SOA and NS records of the zone are left out.
func (s *suite) records(ctx context.Context) (map[string]string, error) {
	rrsets, err := s.client.ListRRSets(ctx, s.domain)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, rrset := range rrsets {
		name := "@"
		if rrset.Name != s.domain+"." {
			name = strings.TrimSuffix(rrset.Name, "."+s.domain+".")
		} else if rrset.Type == "SOA" || rrset.Type == "NS" {
			continue
		}
		var contents []string
		for _, r := range rrset.Records {
			contents = append(contents, r.Content)
		}
		sort.Strings(contents)
		out[name+"/"+rrset.Type] = fmt.Sprintf("%d %s", rrset.TTL, strings.Join(contents, ", "))
	}
	return out, nil
}

// eventually retries check until it returns nil or the timeout is over.
func (s *suite) eventually(what string, check func(ctx context.Context) error) {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	var err error
	for {
		if err = check(ctx); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			s.t.Fatalf("%s: gave up after %s: %v", what, timeout, err)
		case <-time.After(3 * time.Second):
		}
	}
}

// expectRecords waits until the given record sets exist with exactly this
// content. Record sets that are not listed, like ownership records, are ignored.
func (s *suite) expectRecords(what string, want map[string]string) {
	s.t.Helper()
	s.eventually(what, func(ctx context.Context) error {
		got, err := s.records(ctx)
		if err != nil {
			return err
		}
		var diff []string
		for key, w := range want {
			if got[key] != w {
				diff = append(diff, fmt.Sprintf("%s: got %q, want %q", key, got[key], w))
			}
		}
		if len(diff) > 0 {
			sort.Strings(diff)
			return fmt.Errorf("records differ:\n  %s", strings.Join(diff, "\n  "))
		}
		return nil
	})
}

// resolver asks one authoritative name server directly. It uses TCP because
// UDP port 53 is not reachable from every environment the tests run in.
func resolver(server string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", server)
		},
	}
}

func (s *suite) expectDNS(what string, lookup func(ctx context.Context, r *net.Resolver) ([]string, error), want ...string) {
	s.t.Helper()
	for _, server := range []string{nameServer1, nameServer2} {
		s.eventually(what+" on "+server, func(ctx context.Context) error {
			got, err := lookup(ctx, resolver(server))
			if err != nil {
				if dnsErr, ok := err.(*net.DNSError); !ok || !dnsErr.IsNotFound {
					return err
				}
				got = nil
			}
			sort.Strings(got)
			if !slices.Equal(got, want) {
				return fmt.Errorf("got %v, want %v", got, want)
			}
			return nil
		})
	}
}

func (s *suite) appliedChanges() int {
	s.t.Helper()
	logs := s.kubectl("", "-n", s.namespace, "logs", "deploy/"+s.deployment, "-c", "webhook", "--tail=-1")
	return strings.Count(logs, "applying change")
}

// expectOtherLog waits until the log of the external-dns with the other
// provider contains the line.
func (s *suite) expectOtherLog(what, line string) {
	s.t.Helper()
	s.eventually(what, func(context.Context) error {
		logs := s.kubectl("", "-n", s.namespace, "logs", "deploy/"+s.otherDeployment, "-c", "external-dns", "--tail=-1")
		if !strings.Contains(logs, line) {
			return fmt.Errorf("no %q in the log of %s", line, s.otherDeployment)
		}
		return nil
	})
}

func rrset(name, recordType string, contents ...string) rcodezero.RRSet {
	rs := rcodezero.RRSet{Name: name, Type: recordType, TTL: 300}
	for _, c := range contents {
		rs.Records = append(rs.Records, rcodezero.Record{Content: c})
	}
	return rs
}

// foreignRecords are records of a person and of another external-dns that
// are in the zone before external-dns gets to it. The test tries to take over
// some of them. They must survive everything the test does.
func foreignRecords() []rcodezero.RRSet {
	return []rcodezero.RRSet{
		rrset("foreign", "A", "192.0.2.100"),
		rrset("taken", "TXT", `"made by hand"`),
		rrset("theirs", "A", "192.0.2.102"),
		rrset("a._extdns.theirs", "TXT", `"heritage=external-dns,external-dns/owner=other-cluster,external-dns/resource=crd/default/x"`),
	}
}

// laterForeignRecords are added by hand to names external-dns already
// manages, next to its own records of other types.
func laterForeignRecords() []rcodezero.RRSet {
	return []rcodezero.RRSet{
		rrset("www", "TXT", `"made by hand"`),
		rrset("mail", "A", "192.0.2.101"),
	}
}

// want returns rrsets in the format of records(), merged into into.
func want(into map[string]string, rrsets ...rcodezero.RRSet) map[string]string {
	if into == nil {
		into = map[string]string{}
	}
	for _, rs := range rrsets {
		var contents []string
		for _, r := range rs.Records {
			contents = append(contents, r.Content)
		}
		sort.Strings(contents)
		into[rs.Name+"/"+rs.Type] = fmt.Sprintf("%d %s", rs.TTL, strings.Join(contents, ", "))
	}
	return into
}

func (s *suite) manifests(aTargets []string, aTTL int) string {
	other := ""
	if s.otherDomain != "" {
		other = fmt.Sprintf(`
    - dnsName: www.%s
      recordType: A
      targets: ["192.0.2.30"]`, s.otherDomain)
	}
	return fmt.Sprintf(`
apiVersion: externaldns.k8s.io/v1alpha1
kind: DNSEndpoint
metadata:
  name: e2e
  namespace: default
spec:
  endpoints:
    - dnsName: %[1]s
      recordType: CNAME
      targets: ["apex.example.org"]
    - dnsName: www.%[1]s
      recordType: A
      recordTTL: %[3]d
      targets: [%[2]s]
    - dnsName: www.%[1]s
      recordType: AAAA
      targets: ["2001:db8::10"]
    - dnsName: "*.wild.%[1]s"
      recordType: A
      targets: ["192.0.2.20"]
    - dnsName: alias.%[1]s
      recordType: CNAME
      recordTTL: 300
      targets: ["www.example.org"]
    - dnsName: txt.%[1]s
      recordType: TXT
      targets: ["v=spf1 include:example.org -all"]
    - dnsName: mail.%[1]s
      recordType: MX
      targets: ["10 mx1.example.org", "20 mx2.example.org"]
    - dnsName: _sip._tcp.%[1]s
      recordType: SRV
      targets: ["10 5 5060 sip.example.org."]
    - dnsName: delegated.%[1]s
      recordType: NS
      targets: ["ns1.example.org", "ns2.example.org"]
    # Belong to someone else and must not be taken over.
    - dnsName: foreign.%[1]s
      recordType: A
      targets: ["192.0.2.200"]
    - dnsName: theirs.%[1]s
      recordType: A
      targets: ["192.0.2.201"]
    - dnsName: taken.%[1]s
      recordType: A
      targets: ["192.0.2.202"]%[4]s
---
apiVersion: v1
kind: Service
metadata:
  name: e2e
  namespace: default
  annotations:
    external-dns.kubernetes.io/hostname: svc.%[1]s
    external-dns.kubernetes.io/ttl: "600"
spec:
  type: ExternalName
  externalName: backend.example.org
`, s.domain, `"`+strings.Join(aTargets, `", "`)+`"`, aTTL, other)
}

func TestRecordLifecycle(t *testing.T) {
	s := &suite{
		t:           t,
		domain:      mustEnv(t, "E2E_DOMAIN"),
		kubeContext: mustEnv(t, "E2E_KUBE_CONTEXT"),
		namespace:   mustEnv(t, "E2E_NAMESPACE"),
		deployment:  mustEnv(t, "E2E_DEPLOYMENT"),

		otherDeployment: os.Getenv("E2E_OTHER_DEPLOYMENT"),
		otherDomain:     os.Getenv("E2E_OTHER_DOMAIN"),
	}
	s.client = testzone.NewClient(t)
	// Whatever happens, leave neither records nor Kubernetes objects behind:
	// the zone goes away with everything in it when the test is over.
	testzone.Create(t, s.client, s.domain)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := s.client.Put(ctx, s.domain, foreignRecords()...); err != nil {
		t.Fatalf("put foreign records: %v", err)
	}
	t.Cleanup(func() {
		_ = exec.Command("kubectl", "--context", s.kubeContext, "-n", "default", "delete", "dnsendpoint/e2e", "service/e2e", "--ignore-not-found").Run()
	})

	// run.sh sets an owner ID of its own, which external-dns writes into
	// every ownership record.
	owner := `"heritage=external-dns,external-dns/owner=` + mustEnv(t, "E2E_OWNER") + `,external-dns/resource=`

	t.Log("creating records")
	s.kubectl(s.manifests([]string{"192.0.2.10", "192.0.2.11"}, 120), "apply", "-f", "-")
	created := map[string]string{
		// A CNAME on the zone apex is stored as ALIAS.
		"@/ALIAS":                      "300 apex.example.org.",
		"cname._extdns/TXT":            "300 " + owner + `crd/default/e2e"`,
		"www/A":                        "120 192.0.2.10, 192.0.2.11",
		"www/AAAA":                     "300 2001:db8::10",
		"*.wild/A":                     "300 192.0.2.20",
		"alias/CNAME":                  "300 www.example.org.",
		"txt/TXT":                      `300 "v=spf1 include:example.org -all"`,
		"mail/MX":                      "300 10 mx1.example.org., 20 mx2.example.org.",
		"_sip._tcp/SRV":                "300 10 5 5060 sip.example.org.",
		"delegated/NS":                 "300 ns1.example.org., ns2.example.org.",
		"svc/CNAME":                    "600 backend.example.org.",
		"a._extdns.www/TXT":            "300 " + owner + `crd/default/e2e"`,
		"aaaa._extdns.www/TXT":         "300 " + owner + `crd/default/e2e"`,
		"a._extdns._wildcard.wild/TXT": "300 " + owner + `crd/default/e2e"`,
		"cname._extdns.alias/TXT":      "300 " + owner + `crd/default/e2e"`,
		"cname._extdns.svc/TXT":        "300 " + owner + `service/default/e2e"`,
		"mx._extdns.mail/TXT":          "300 " + owner + `crd/default/e2e"`,
		"srv._extdns._sip._tcp/TXT":    "300 " + owner + `crd/default/e2e"`,
		"ns._extdns.delegated/TXT":     "300 " + owner + `crd/default/e2e"`,
		"txt._extdns.txt/TXT":          "300 " + owner + `crd/default/e2e"`,
	}
	s.expectRecords("records created", want(created, foreignRecords()...))
	// external-dns does not add records to a name that has records of others.
	if got, err := s.records(context.Background()); err != nil {
		t.Fatal(err)
	} else if _, ok := got["taken/A"]; ok {
		t.Errorf("external-dns added taken/A next to a record it does not own")
	}

	t.Log("adding records by hand next to the ones of external-dns")
	if err := s.client.Put(context.Background(), s.domain, laterForeignRecords()...); err != nil {
		t.Fatalf("put records: %v", err)
	}
	foreign := want(nil, slices.Concat(foreignRecords(), laterForeignRecords())...)

	t.Log("checking the authoritative name servers")
	s.expectDNS("A www", func(ctx context.Context, r *net.Resolver) ([]string, error) {
		addrs, err := r.LookupNetIP(ctx, "ip4", "www."+s.domain)
		var out []string
		for _, a := range addrs {
			out = append(out, a.String())
		}
		return out, err
	}, "192.0.2.10", "192.0.2.11")
	s.expectDNS("A below the wildcard", func(ctx context.Context, r *net.Resolver) ([]string, error) {
		addrs, err := r.LookupNetIP(ctx, "ip4", "anything.wild."+s.domain)
		var out []string
		for _, a := range addrs {
			out = append(out, a.String())
		}
		return out, err
	}, "192.0.2.20")
	s.expectDNS("TXT txt", func(ctx context.Context, r *net.Resolver) ([]string, error) {
		return r.LookupTXT(ctx, "txt."+s.domain)
	}, "v=spf1 include:example.org -all")
	s.expectDNS("MX mail", func(ctx context.Context, r *net.Resolver) ([]string, error) {
		mxs, err := r.LookupMX(ctx, "mail."+s.domain)
		var out []string
		for _, mx := range mxs {
			out = append(out, fmt.Sprintf("%d %s", mx.Pref, mx.Host))
		}
		return out, err
	}, "10 mx1.example.org.", "20 mx2.example.org.")

	// external-dns reconciles every 5 seconds. If the webhook reported
	// records differently than external-dns wants them, it would update them
	// again and again.
	t.Log("checking that external-dns is settled")
	before := s.appliedChanges()
	time.Sleep(30 * time.Second)
	if after := s.appliedChanges(); after != before {
		t.Errorf("external-dns keeps changing records that are in sync: %d changes within 30s", after-before)
	}

	if s.otherDeployment != "" {
		// Both instances see the same objects. The other one creates the
		// records of the zone both providers have in its own copy of it, and
		// the one in the zone only it has.
		t.Log("checking the external-dns with the other provider")
		s.expectOtherLog("same zone at the other provider", "CREATE: www."+s.domain+" ")
		s.expectOtherLog("zone of the other provider", "CREATE: www."+s.otherDomain+" ")
		// The webhook was never asked for a name in the zone it does not have.
		logs := s.kubectl("", "-n", s.namespace, "logs", "deploy/"+s.deployment, "-c", "webhook", "--tail=-1")
		for _, line := range strings.Split(logs, "\n") {
			if strings.Contains(line, "applying change") && strings.Contains(line, s.otherDomain) {
				t.Errorf("the webhook changed a record of the other provider: %s", line)
			}
		}
	}

	t.Log("updating records")
	s.kubectl(s.manifests([]string{"192.0.2.11", "192.0.2.12"}, 180), "apply", "-f", "-")
	updated := map[string]string{
		"www/A":    "180 192.0.2.11, 192.0.2.12",
		"www/AAAA": "300 2001:db8::10",
	}
	s.expectRecords("records updated", want(updated, slices.Concat(foreignRecords(), laterForeignRecords())...))
	s.expectDNS("A www after the update", func(ctx context.Context, r *net.Resolver) ([]string, error) {
		addrs, err := r.LookupNetIP(ctx, "ip4", "www."+s.domain)
		var out []string
		for _, a := range addrs {
			out = append(out, a.String())
		}
		return out, err
	}, "192.0.2.11", "192.0.2.12")

	t.Log("deleting records")
	s.kubectl("", "-n", "default", "delete", "dnsendpoint/e2e", "service/e2e")
	// Exactly the records of others are left.
	s.eventually("records deleted", func(ctx context.Context) error {
		got, err := s.records(ctx)
		if err != nil {
			return err
		}
		if !maps.Equal(got, foreign) {
			return fmt.Errorf("got record sets %v, want only %v", got, foreign)
		}
		return nil
	})
	if s.otherDeployment != "" {
		s.expectOtherLog("deletion at the other provider", "DELETE: www."+s.otherDomain+" ")
	}
	s.expectDNS("A www after the deletion", func(ctx context.Context, r *net.Resolver) ([]string, error) {
		addrs, err := r.LookupNetIP(ctx, "ip4", "www."+s.domain)
		var out []string
		for _, a := range addrs {
			out = append(out, a.String())
		}
		return out, err
	})
}

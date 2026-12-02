package rcodezero

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRedirectsAreErrors checks that a redirected request fails. net/http
// would repeat a redirected PATCH as a GET, and the change would count as
// applied although it was never made.
func TestRedirectsAreErrors(t *testing.T) {
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if strings.HasPrefix(r.URL.Path, "/old/") {
			http.Redirect(w, r, strings.TrimPrefix(r.URL.Path, "/old"), http.StatusMovedPermanently)
			return
		}
		_, _ = w.Write([]byte(`{"data":[],"current_page":1,"last_page":1}`))
	}))
	defer srv.Close()

	given := &http.Client{}
	c, err := NewClient(srv.URL+"/old", "token", WithHTTPClient(given))
	if err != nil {
		t.Fatal(err)
	}
	if given.CheckRedirect != nil {
		t.Errorf("NewClient changed the HTTP client it was given")
	}

	check := func(what string, err error) {
		t.Helper()
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusMovedPermanently {
			t.Errorf("%s: got %v, want an APIError with status 301", what, err)
			return
		}
		if IsTemporary(err) {
			t.Errorf("%s: a redirect is reported as temporary", what)
		}
	}
	check("PATCH", c.PatchRRSets(t.Context(), "example.test", []RRSetChange{{Name: "www.example.test.", Type: "A", ChangeType: ChangeTypeDelete}}))
	_, err = c.ListZones(t.Context())
	check("GET", err)

	want := []string{"PATCH /old/api/v2/zones/example.test/rrsets", "GET /old/api/v2/zones"}
	if strings.Join(requests, ", ") != strings.Join(want, ", ") {
		t.Errorf("requests: %v, want %v", requests, want)
	}
}

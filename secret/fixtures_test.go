package secret_test

import (
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/david-aggeler/keel/internal/redactdata"
	"github.com/david-aggeler/keel/internal/secretdata"
	"github.com/david-aggeler/keel/secret"
)

func fixtures(t *testing.T) secretdata.Data {
	t.Helper()
	raw, err := os.ReadFile("testdata/generated.txt")
	if err != nil {
		t.Fatal(err)
	}
	data, err := secretdata.Read(raw)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

type urlParts struct {
	user, host, path, query, fragment string
	forceQuery, upperScheme           bool
}

// fixtureURL fills a generated shape with synthetic components. It verifies
// structural agreement so changing a shape requires updating its test row.
func fixtureURL(t *testing.T, index int, parts urlParts) string {
	t.Helper()
	raw, err := fillFixtureURL(fixtures(t).URLShapes[index].Shape, parts)
	if err != nil {
		t.Fatalf("fixture URL shape %d: %v", index, err)
	}
	return raw
}

// fillFixtureURL assembles the parts, then requires the run-log collector to
// record exactly the selected shape for the result: scheme, userinfo form,
// port, depth, the decoded query keys with their counts and fragment.
func fillFixtureURL(shape redactdata.URLShape, parts urlParts) (string, error) {
	scheme := shape.Scheme
	if parts.upperScheme {
		scheme = strings.ToUpper(scheme)
	}
	raw := scheme + "://"
	if parts.user != "" || shape.Userinfo != "none" {
		raw += parts.user + "@"
	}
	raw += parts.host + parts.path
	if parts.query != "" || parts.forceQuery || len(shape.Keys) > 0 {
		raw += "?" + parts.query
	}
	if parts.fragment != "" || shape.Fragment {
		raw += "#" + parts.fragment
	}
	got, err := redactdata.ShapeOf(raw)
	if err != nil {
		return "", err
	}
	if !reflect.DeepEqual(got, shape) {
		return "", fmt.Errorf("parts fill shape %+v, fixture is %+v", got, shape)
	}
	return raw, nil
}

func markerInputs(t *testing.T, urlsOnly bool) []string {
	t.Helper()
	var result []string
	for _, marker := range fixtures(t).Markers {
		// Percent decoding is a URL-loader contract, not a Value contract.
		if !urlsOnly && marker.Producer == "encoded-password" {
			continue
		}
		if urlsOnly && !strings.HasPrefix(marker.Producer, "url-") && marker.Producer != "encoded-password" {
			continue
		}
		value := marker.Value
		if marker.PercentPassword {
			value = strings.ReplaceAll(value, "*", "%2A")
		}
		result = append(result, value)
		// The masked-query producer's bracket marker, percent-encoded, must be
		// refused in a query value and as a username alone.
		if urlsOnly && marker.Producer == "url-query" {
			_, bare, _ := strings.Cut(marker.Value, "?")
			encoded := url.QueryEscape(bare)
			result = append(result, "https://h.example/p?token="+encoded, "https://"+encoded+"@git.example/r")
		}
	}
	return result
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestSecretFixturePrecision(t *testing.T) {
	data := fixtures(t)
	for _, raw := range data.Precision[:3] {
		var v secret.Value
		if err := v.UnmarshalText([]byte(raw)); err != nil || useString(t, v) != raw {
			t.Errorf("precision %q: %v", raw, err)
		}
	}
	u := mustParse(t, "https://api.example.com/v1")
	m, err := u.WithMaskedAuthority(data.Precision[3], secret.New("k-test-0123456789"))
	if err != nil {
		t.Fatal(err)
	}
	assertRenders(t, "host-like alias", m, "https://[REDACTED:a124a727][host.example.com]/v1")
}

// DHF-TEST: keel/requirement-216 keel/ac-1105
func TestFixtureURLRejectsShapeMismatch(t *testing.T) {
	shapes := fixtures(t).URLShapes
	for _, c := range []struct {
		name  string
		index int
		parts urlParts
	}{
		{"other key", 24, urlParts{host: "h.example", path: "/p", query: "other=1"}},
		{"missing duplicate", 24, urlParts{host: "h.example", path: "/p", query: "Sig=1&sig=2"}},
		{"extra duplicate", 24, urlParts{host: "h.example", path: "/p", query: "Sig=1&sig=2&sig=3&sig=4"}},
		{"case differs", 25, urlParts{host: "h.example", path: "/p", query: "token=1&token=2"}},
		{"query on keyless shape", 3, urlParts{host: "h.example", path: "/p", query: "a=1"}},
		{"port missing", 0, urlParts{user: "app:pw", host: "db", path: "/x", query: "sslmode=disable"}},
		{"port unexpected", 13, urlParts{user: "app:pw", host: "db:5432", path: "/x"}},
		{"user only for user-password", 2, urlParts{user: "app", host: "h.example", path: "/r"}},
		{"password for user", 1, urlParts{user: "tok:pw", host: "h.example", path: "/r"}},
		{"empty password for user-password", 2, urlParts{user: "app:", host: "h.example", path: "/r"}},
		{"userinfo on none", 3, urlParts{user: "app", host: "h.example", path: "/p"}},
		{"depth", 3, urlParts{host: "h.example", path: "/a/b"}},
		{"fragment on shape without one", 3, urlParts{host: "h.example", path: "/p", fragment: "f"}},
	} {
		if raw, err := fillFixtureURL(shapes[c.index].Shape, c.parts); err == nil {
			t.Errorf("%s: accepted %q for shape %d", c.name, raw, c.index)
		}
	}
	// Positive control: the same keys and counts in any order and spelling fits.
	if _, err := fillFixtureURL(shapes[24].Shape, urlParts{host: "h.example", path: "/p", query: "sig=1&%53ig=2&sig=3"}); err != nil {
		t.Errorf("positive control: %v", err)
	}
}

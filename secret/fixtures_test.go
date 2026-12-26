package secret_test

import (
	"os"
	"strings"
	"testing"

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
	shape := fixtures(t).URLShapes[index].Shape
	scheme := shape.Scheme
	if parts.upperScheme {
		scheme = strings.ToUpper(scheme)
	}
	raw := scheme + "://"
	if shape.Userinfo != "none" {
		raw += parts.user + "@"
	} else if parts.user != "" {
		t.Fatal("unexpected userinfo")
	}
	raw += parts.host + parts.path
	depth := 0
	for _, part := range strings.Split(parts.path, "/") {
		if part != "" {
			depth++
		}
	}
	if depth != shape.Depth {
		t.Fatal("path does not fill fixture shape")
	}
	if len(shape.Keys) > 0 || parts.forceQuery {
		raw += "?" + parts.query
	}
	if shape.Fragment {
		raw += "#" + parts.fragment
	}
	return raw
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

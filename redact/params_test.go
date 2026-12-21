package redact_test

import (
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-195, keel/ac-952, keel/ac-953
func TestLibpqParameterGrammar(t *testing.T) {
	for _, tc := range [][2]string{
		{`host=db password='a b c' user=u`, `host=db password=*** user=u`},
		{`host=db password = s3cret user=u`, `host=db password = *** user=u`},
		{`password='it\'s' dbname=x`, `password=*** dbname=x`},
		{`password=a\ b user=u`, `password=*** user=u`},
		{"SSLPassword\t=\t'x y'", "SSLPassword\t=\t***"},
		{`host=db password='never closed user=u`, `host=db password=***`},
		{`https://h/p?password=x&user=u`, `https://h/p?password=***&user=u`},
		{"password =\nnext line", "password =\nnext line"},
		{`password_policy = strict`, `password_policy = strict`},
		{`password: see vault`, `password: see vault`},
		{`password='a\\b' user=u`, `password=*** user=u`},
		{"password='unterminated\nnext line", "password=***\nnext line"},
		{`?token = 'a b'&access_token=abc&user=u`, `?token = ***&access_token=***&user=u`},
		{`?token=a\ b&user=u`, `?token=***&user=u`},
		{"?token =\nnext line", "?token =\nnext line"},
	} {
		if got := redact.Default().RedactString(tc[0]); got != tc[1] {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
}

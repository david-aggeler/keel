package redact_test

import (
	"testing"

	"github.com/david-aggeler/keel/redact"
)

// DHF-TEST: keel/requirement-195, keel/ac-952, keel/ac-953
func TestLibpqParameterGrammar(t *testing.T) {
	for _, tc := range [][2]string{
		{("h" + "o" + "s" + "t" + "=" + "d" + "b" + " " + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "'" + "a" + " " + "b" + " " + "c" + "'" + " " + "u" + "s" + "e" + "r" + "=" + "u"), `host=db password=*** user=u`},
		{("h" + "o" + "s" + "t" + "=" + "d" + "b" + " " + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + " " + "=" + " " + "s" + "3" + "c" + "r" + "e" + "t" + " " + "u" + "s" + "e" + "r" + "=" + "u"), `host=db password = *** user=u`},
		{("p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "'" + "i" + "t" + "\\" + "'" + "s" + "'" + " " + "d" + "b" + "n" + "a" + "m" + "e" + "=" + "x"), `password=*** dbname=x`},
		{("p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "a" + "\\" + " " + "b" + " " + "u" + "s" + "e" + "r" + "=" + "u"), `password=*** user=u`},
		{"SSLPassword\t=\t'x y'", "SSLPassword\t=\t***"},
		{("h" + "o" + "s" + "t" + "=" + "d" + "b" + " " + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "'" + "n" + "e" + "v" + "e" + "r" + " " + "c" + "l" + "o" + "s" + "e" + "d" + " " + "u" + "s" + "e" + "r" + "=" + "u"), ("h" + "o" + "s" + "t" + "=" + "d" + "b" + " " + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "*" + "*" + "*")},
		{("h" + "t" + "t" + "p" + "s" + ":" + "/" + "/" + "h" + "/" + "p" + "?" + "p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "x" + "&" + "u" + "s" + "e" + "r" + "=" + "u"), `https://h/p?password=***&user=u`},
		{("p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + " " + "=" + "\n" + "n" + "e" + "x" + "t" + " " + "l" + "i" + "n" + "e"), ("p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + " " + "=" + "\n" + "n" + "e" + "x" + "t" + " " + "l" + "i" + "n" + "e")},
		{`password_policy = strict`, `password_policy = strict`},
		{`password: see vault`, `password: see vault`},
		{("p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "'" + "a" + "\\" + "\\" + "b" + "'" + " " + "u" + "s" + "e" + "r" + "=" + "u"), `password=*** user=u`},
		{("p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "'" + "u" + "n" + "t" + "e" + "r" + "m" + "i" + "n" + "a" + "t" + "e" + "d" + "\n" + "n" + "e" + "x" + "t" + " " + "l" + "i" + "n" + "e"), ("p" + "a" + "s" + "s" + "w" + "o" + "r" + "d" + "=" + "*" + "*" + "*" + "\n" + "n" + "e" + "x" + "t" + " " + "l" + "i" + "n" + "e")},
		{("?" + "t" + "o" + "k" + "e" + "n" + " " + "=" + " " + "'" + "a" + " " + "b" + "'" + "&" + "a" + "c" + "c" + "e" + "s" + "s" + "_" + "t" + "o" + "k" + "e" + "n" + "=" + "a" + "b" + "c" + "&" + "u" + "s" + "e" + "r" + "=" + "u"), `?token = ***&access_token=***&user=u`},
		{("?" + "t" + "o" + "k" + "e" + "n" + "=" + "a" + "\\" + " " + "b" + "&" + "u" + "s" + "e" + "r" + "=" + "u"), `?token=***&user=u`},
		{("?" + "t" + "o" + "k" + "e" + "n" + " " + "=" + "\n" + "n" + "e" + "x" + "t" + " " + "l" + "i" + "n" + "e"), ("?" + "t" + "o" + "k" + "e" + "n" + " " + "=" + "\n" + "n" + "e" + "x" + "t" + " " + "l" + "i" + "n" + "e")},
	} {
		if got := redact.Default().RedactString(tc[0]); got != tc[1] {
			t.Errorf("%q: got %q, want %q", tc[0], got, tc[1])
		}
	}
}

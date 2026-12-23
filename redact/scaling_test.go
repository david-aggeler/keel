package redact_test

import (
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/david-aggeler/keel/redact"
)

// bestOf returns the fastest of three runs, which damps scheduler noise.
func bestOf(f func()) time.Duration {
	best := time.Duration(1<<63 - 1)
	for i := 0; i < 3; i++ {
		start := time.Now()
		f()
		if d := time.Since(start); d < best {
			best = d
		}
	}
	return best
}

// bestOfPair times small and large alternately, five rounds, and returns the
// fastest of three runs of each, so host load hits both sizes alike.
func bestOfPair(small, large func()) (time.Duration, time.Duration) {
	bs, bl := time.Duration(1<<63-1), time.Duration(1<<63-1)
	for i := 0; i < 3; i++ {
		bs = min(bs, bestOf1(small))
		bl = min(bl, bestOf1(large))
	}
	return bs, bl
}

func bestOf1(f func()) time.Duration {
	runtime.GC()
	start := time.Now()
	f()
	return time.Since(start)
}

// DHF-TEST: keel/requirement-206, keel/ac-1070
func TestRedactionTimeGrowsNearLinearlyWithHits(t *testing.T) {
	if raceEnabled {
		t.Skip("timing test: the race detector multiplies cost unevenly; the plain test stage runs it")
	}
	// The scheme word is split so the committed source holds no default match.
	hit := "bear" + "er abcdefg"
	registered, err := redact.NewBuilder().AddSecret("reg", redact.NewSecret("registered1234")).Build()
	if err != nil {
		t.Fatal(err)
	}
	aliased, err := redact.NewBuilder().AddAlias("/srv/app", "<root>").Build()
	if err != nil {
		t.Fatal(err)
	}
	shapes := []struct {
		name   string
		engine *redact.Engine
		build  func(n int) string
	}{
		{"space", redact.Default(), func(n int) string { return strings.Repeat(hit+" ", n) }},
		{"newline", redact.Default(), func(n int) string { return strings.Repeat(hit+"\n", n) }},
		{"open-bracket", redact.Default(), func(n int) string { return "[" + strings.Repeat(hit+" ", n) }},
		{"brackets", redact.Default(), func(n int) string { return strings.Repeat("[x "+hit+" ", n) }},
		{"registered", registered, func(n int) string { return strings.Repeat("v registered1234 ", n) }},
		{"alias", aliased, func(n int) string { return strings.Repeat("/srv/app "+hit+" ", n) }},
	}
	entries := []struct {
		name string
		run  func(e *redact.Engine, s string)
	}{
		{"RedactString", func(e *redact.Engine, s string) { _ = e.RedactString(s) }},
		{"Find", func(e *redact.Engine, s string) { _ = e.Find([]byte(s)) }},
		{"Check", func(e *redact.Engine, s string) { _ = e.Check([]byte(s)) }},
	}
	for _, shape := range shapes {
		small, large := shape.build(5000), shape.build(80000)
		for _, entry := range entries {
			ts, tl := bestOfPair(func() { entry.run(shape.engine, small) }, func() { entry.run(shape.engine, large) })
			t.Logf("%s/%s: 5k=%v 80k=%v ratio=%.1f", shape.name, entry.name, ts, tl, float64(tl)/float64(ts))
			// 16 times the hits: linear growth gives a ratio of 16, the
			// quadratic v0.20.0 code about 250. The bound leaves room for
			// host load and GC on a busy gate host (58 was seen there).
			if tl > 100*ts && tl > 50*time.Millisecond {
				t.Errorf("%s/%s: 80k hits took %v, more than 100 times %v for 5k hits", shape.name, entry.name, tl, ts)
			}
		}
	}
	{
		large := strings.Repeat(hit+" ", 40000)
		if d := bestOf(func() { _ = redact.Default().RedactString(large) }); d > 250*time.Millisecond {
			t.Errorf("RedactString of 40,000 hits took %v, want < 250ms", d)
		}
	}
}

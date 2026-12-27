package exec

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/david-aggeler/keel/redact"
	"github.com/david-aggeler/keel/secret"
)

// capturedLine is one record emitted by captureWriter, reduced to the fields
// this white-box test asserts on.
type capturedLine struct {
	level          string
	data           string
	declaredLevel  string
	truncatedBytes uint64
}

// recordingProcessLogger implements Logger and captures the level and
// "data" field of each process-output record.
type recordingProcessLogger struct {
	lines []capturedLine
}

func (l *recordingProcessLogger) record(level, msg string, args ...any) {
	if msg != "process output" {
		return
	}
	line := capturedLine{level: level}
	for i := 0; i+1 < len(args); i += 2 {
		key, _ := args[i].(string)
		switch key {
		case "data":
			line.data, _ = args[i+1].(string)
		case "truncated_bytes":
			line.truncatedBytes, _ = args[i+1].(uint64)
		case "declared_level":
			line.declaredLevel, _ = args[i+1].(string)
		}
	}
	l.lines = append(l.lines, line)
}

func (l *recordingProcessLogger) Debug(msg string, args ...any) { l.record("DEBUG", msg, args...) }
func (l *recordingProcessLogger) Error(msg string, args ...any) { l.record("ERROR", msg, args...) }
func (l *recordingProcessLogger) Info(msg string, args ...any)  {}
func (l *recordingProcessLogger) InfoContext(_ context.Context, msg string, args ...any) {
}

// DHF-TEST: keel/requirement-24
func TestCaptureWriterBuffersLinesAcrossSplitWrites(t *testing.T) {
	logger := &recordingProcessLogger{}
	w := &captureWriter{logger: logger, streamName: "stderr"}

	// A single logical line "error\n" delivered as two separate writes must
	// produce ONE record, not two fragments.
	mustWrite(t, w, "err")
	mustWrite(t, w, "or\n")
	// A blank line spanning the boundary is dropped.
	mustWrite(t, w, "\n")
	// A complete line plus the start of the next, split across the boundary.
	mustWrite(t, w, "second line\nthird ")
	mustWrite(t, w, "line\n")
	// A trailing unterminated fragment is only emitted on flush.
	mustWrite(t, w, "final no newline")

	// "error", "second line", "third line" are complete; "final no newline" is
	// still a pending fragment and must NOT be logged until flush.
	if got := len(logger.lines); got != 3 {
		t.Fatalf("before flush: %d records %#v, want 3 (trailing fragment must not be logged early)", got, logger.lines)
	}

	w.flush()

	want := []string{"error", "second line", "third line", "final no newline"}
	if len(logger.lines) != len(want) {
		t.Fatalf("records = %#v, want %v", logger.lines, want)
	}
	for i, expect := range want {
		if logger.lines[i].data != expect {
			t.Fatalf("record[%d].data = %q, want %q (all: %#v)", i, logger.lines[i].data, expect, logger.lines)
		}
		if logger.lines[i].level != "DEBUG" {
			t.Fatalf("record[%d].level = %q, want DEBUG (the stream-independent default)", i, logger.lines[i].level)
		}
	}
}

// DHF-TEST: keel/requirement-24
func TestCaptureWriterFlushIsIdempotentAndClearsPending(t *testing.T) {
	logger := &recordingProcessLogger{}
	w := &captureWriter{logger: logger, streamName: "stdout"}

	mustWrite(t, w, "only partial")
	w.flush()
	w.flush() // second flush must be a no-op

	if len(logger.lines) != 1 {
		t.Fatalf("records = %#v, want exactly 1 after double flush", logger.lines)
	}
	if logger.lines[0].data != "only partial" || logger.lines[0].level != "DEBUG" {
		t.Fatalf("record = %#v, want stdout DEBUG %q", logger.lines[0], "only partial")
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-889)
func TestCaptureWriterCapsAnOverlongPendingLine(t *testing.T) {
	for _, terminator := range []string{"\n", ""} {
		name := "newline"
		if terminator == "" {
			name = "flush"
		}
		t.Run(name, func(t *testing.T) {
			logger := &recordingProcessLogger{}
			tail := &outputTail{}
			w := &captureWriter{logger: logger, streamName: "stdout", tail: tail}
			line := strings.Repeat("x", maxLogLineBytes-1) + "é" + strings.Repeat("y", 37)
			mustWrite(t, w, line+terminator)
			if got := w.pending.Len(); got > maxLogLineBytes {
				t.Fatalf("pending bytes = %d, want at most %d", got, maxLogLineBytes)
			}
			if terminator == "" {
				w.flush()
			}
			if len(logger.lines) != 1 {
				t.Fatalf("records = %#v, want one truncated line", logger.lines)
			}
			got := logger.lines[0]
			if len(got.data) > maxLogLineBytes || !utf8.ValidString(got.data) {
				t.Fatalf("logged data bytes/valid = %d/%v, want at most %d valid bytes", len(got.data), utf8.ValidString(got.data), maxLogLineBytes)
			}
			if got.truncatedBytes != uint64(len(line)) {
				t.Fatalf("truncated_bytes = %d, want %d", got.truncatedBytes, len(line)-len(got.data))
			}
			tailLines := tail.lines()
			if len(tailLines) != 1 || tailLines[0].truncated != uint64(len(line)) {
				t.Fatalf("tail = %#v, want one line with all earlier and tail truncation counted", tailLines)
			}
		})
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-889)
func TestCaptureWriterRedactsCredentialSpanningLogLineCap(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retained  string
		dropped   string
		forbidden string
	}{
		{
			name:      "shrinking DSN redaction",
			retained:  " postgres://user:cutoff-spanning-secret",
			dropped:   "@database.example/app",
			forbidden: "cutoff-spanning-secret",
		},
		{
			name:      "expanding bearer redaction",
			retained:  " Bearer a",
			dropped:   " trailing suffix",
			forbidden: "Bearer a",
		},
	} {
		for _, terminator := range []string{"\n", ""} {
			name := "newline"
			if terminator == "" {
				name = "flush"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				logger := &recordingProcessLogger{}
				w := &captureWriter{logger: logger, streamName: "stderr"}
				line := strings.Repeat("x", maxLogLineBytes-len(tc.retained)) + tc.retained + tc.dropped

				mustWrite(t, w, line+terminator)
				if terminator == "" {
					w.flush()
				}

				if len(logger.lines) != 1 {
					t.Fatalf("records = %#v, want one truncated line", logger.lines)
				}
				got := logger.lines[0]
				if strings.Contains(got.data, tc.forbidden) {
					t.Fatalf("logged data exposes credential fragment %q", tc.forbidden)
				}
				if len(got.data) > maxLogLineBytes {
					t.Fatalf("logged data bytes = %d, want at most %d", len(got.data), maxLogLineBytes)
				}
				if got.truncatedBytes != uint64(len(line)) {
					t.Fatalf("truncated_bytes = %d, want %d", got.truncatedBytes, len(line)-len(got.data))
				}
			})
		}
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-889)
func TestCaptureWriterKeepsExpandingRedactionTruncationExact(t *testing.T) {
	for _, terminator := range []string{"\n", ""} {
		name := "newline"
		if terminator == "" {
			name = "flush"
		}
		t.Run(name, func(t *testing.T) {
			logger := &recordingProcessLogger{}
			tail := &outputTail{}
			w := &captureWriter{logger: logger, streamName: "stderr", tail: tail}
			line := append([]byte("Bearer a"), 0xc2)

			if _, err := w.Write(append(append([]byte(nil), line...), terminator...)); err != nil {
				t.Fatalf("Write returned error: %v", err)
			}
			if terminator == "" {
				w.flush()
			}

			if len(logger.lines) != 1 {
				t.Fatalf("records = %#v, want one redacted line", logger.lines)
			}
			got := logger.lines[0]
			if strings.Contains(got.data, "Bearer a") {
				t.Fatalf("logged data exposes credential fragment: %q", got.data)
			}
			if got.truncatedBytes != uint64(len(line)-len(got.data)) {
				t.Fatalf("truncated_bytes = %d, want exact non-negative delta %d", got.truncatedBytes, len(line)-len(got.data))
			}
			tailLines := tail.lines()
			if len(tailLines) != 1 || tailLines[0].truncated != uint64(len(line)-len(got.data)) {
				t.Fatalf("tail = %#v, want exact non-negative truncation", tailLines)
			}
		})
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-889)
func TestCaptureWriterCountsPast32BitMaxInt(t *testing.T) {
	logger := &recordingProcessLogger{}
	tail := &outputTail{}
	const dropped = uint64(1<<31) + 17
	w := &captureWriter{
		logger:         logger,
		streamName:     "stdout",
		tail:           tail,
		pendingDropped: dropped,
		pendingVisible: true,
	}
	w.pending.WriteByte('x')
	// This synthetic discarded line bypasses appendPending; initialize its
	// framing classifier as appendPending does when it first drops bytes.
	w.discardedKey = w.privateKey.DiscardLine()
	w.discardedKey.Write([]byte("x"))

	w.flush()

	if len(logger.lines) != 1 || logger.lines[0].truncatedBytes != dropped+1 {
		t.Fatalf("records = %#v, want truncated_bytes=%d", logger.lines, dropped)
	}
	tailLines := tail.lines()
	if len(tailLines) != 1 || tailLines[0].truncated != dropped+1 {
		t.Fatalf("tail = %#v, want truncated=%d", tailLines, dropped)
	}
	if got, want := saturatingAddUint64(^uint64(0)-1, 2), ^uint64(0); got != want {
		t.Fatalf("overflow-safe byte count = %d, want saturation at %d", got, want)
	}
}

// DHF-TEST: keel/requirement-81 (keel/ac-250)
func TestNewOutputLimitDoesNotCountForNonPositiveMax(t *testing.T) {
	for _, max := range []int{0, -1} {
		limit := newOutputLimit(max, nil)
		if limit != nil {
			t.Fatalf("newOutputLimit(%d) = %v, want nil", max, limit)
		}
	}
}

// DHF-TEST: keel/requirement-24, keel/requirement-81 (keel/ac-889)
func TestCaptureWriterPreservesWhitespaceAcrossSplitUTF8Rune(t *testing.T) {
	space := []byte("\u2003")
	for _, terminator := range []string{"\n", ""} {
		name := "newline"
		if terminator == "" {
			name = "flush"
		}
		t.Run(name, func(t *testing.T) {
			logger := &recordingProcessLogger{}
			w := &captureWriter{logger: logger, streamName: "stdout"}

			if _, err := w.Write(space[:1]); err != nil {
				t.Fatalf("first Write returned error: %v", err)
			}
			if _, err := w.Write(append(append([]byte(nil), space[1:]...), terminator...)); err != nil {
				t.Fatalf("second Write returned error: %v", err)
			}
			if terminator == "" {
				w.flush()
			}
			if len(logger.lines) != 0 {
				t.Fatalf("records = %#v, want a split Unicode whitespace-only line to stay blank", logger.lines)
			}
		})
	}
}

// DHF-TEST: keel/requirement-24, keel/requirement-81 (keel/ac-889)
func TestCaptureWriterHandlesInvalidContinuationAfterSplitUTF8Prefix(t *testing.T) {
	for _, terminator := range []string{"\n", ""} {
		name := "newline"
		if terminator == "" {
			name = "flush"
		}
		t.Run(name, func(t *testing.T) {
			logger := &recordingProcessLogger{}
			w := &captureWriter{logger: logger, streamName: "stdout"}
			prefix := []byte{0xe2, 0x80}

			if _, err := w.Write(prefix); err != nil {
				t.Fatalf("first Write returned error: %v", err)
			}
			if _, err := w.Write(append([]byte{'A'}, terminator...)); err != nil {
				t.Fatalf("second Write returned error: %v", err)
			}
			if terminator == "" {
				w.flush()
			}
			if len(logger.lines) != 1 {
				t.Fatalf("records = %#v, want one visible malformed UTF-8 line", logger.lines)
			}
			if got, want := []byte(logger.lines[0].data), append(prefix, 'A'); !bytes.Equal(got, want) {
				t.Fatalf("logged data = %v, want %v", got, want)
			}
		})
	}
}

// DHF-TEST: keel/requirement-24, keel/requirement-81 (keel/ac-889)
func TestCaptureWriterClassifiesOnlyRetainedPrefixOfOverlongLine(t *testing.T) {
	for _, terminator := range []string{"\n", ""} {
		name := "newline"
		if terminator == "" {
			name = "flush"
		}
		t.Run(name, func(t *testing.T) {
			logger := &recordingProcessLogger{}
			var classified string
			w := &captureWriter{
				logger:     logger,
				streamName: "stdout",
				classify: func(_ string, line string) LineClass {
					classified = line
					if strings.Contains(line, "LEVEL=ERROR") {
						return LineClass{Level: slog.LevelError, DeclaredLevel: slog.LevelError}
					}
					return LineClass{}
				},
			}
			line := strings.Repeat("x", maxLogLineBytes) + " LEVEL=ERROR"

			mustWrite(t, w, line+terminator)
			if terminator == "" {
				w.flush()
			}

			if got, want := classified, ""; got != want {
				t.Fatalf("classified line bytes = %d, want retained prefix bytes = %d", len(got), len(want))
			}
			if len(logger.lines) != 1 || logger.lines[0].level != "DEBUG" || logger.lines[0].declaredLevel != "" {
				t.Fatalf("records = %#v, want suffix marker outside the classification boundary", logger.lines)
			}
			if got, want := logger.lines[0].truncatedBytes, uint64(len(line)); got != want {
				t.Fatalf("truncated_bytes = %d, want %d", got, want)
			}
		})
	}
}

func mustWrite(t *testing.T, w *captureWriter, s string) {
	t.Helper()
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatalf("Write(%q) returned error: %v", s, err)
	}
}

// failingStream is a caller's writer that reports consuming consumed bytes and
// then fails, covering both the "consumed nothing" and the partial-write shapes
// io.Writer permits.
type failingStream struct {
	consumed int
	err      error
}

func (t *failingStream) Write(p []byte) (int, error) {
	n := t.consumed
	if n > len(p) {
		n = len(p)
	}
	return n, t.err
}

// remainingBudget reports the bytes the shared output ceiling will still admit.
func remainingBudget(l *outputLimit) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.max - l.used
}

// DHF-TEST: keel/requirement-81, keel/requirement-203
func TestCaptureWriterCountsReadBytesWhenWriterFails(t *testing.T) {
	streamErr := errors.New("caller writer refused the chunk")
	chunk := []byte("child output chunk\n")

	cases := []struct {
		name           string
		max            int
		streamConsumed int
		wantKept       int
	}{
		{name: "writer consumed nothing", max: 1024, streamConsumed: 0, wantKept: 0},
		{name: "writer consumed a prefix", max: 1024, streamConsumed: 4, wantKept: 4},
		{name: "chunk truncated by the ceiling", max: 6, streamConsumed: 0, wantKept: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			limit := newOutputLimit(tc.max, nil)
			w := &captureWriter{
				stream:     &failingStream{consumed: tc.streamConsumed, err: streamErr},
				streamName: "stdout",
				limit:      limit,
			}
			before := remainingBudget(limit)

			n, err := w.Write(chunk)

			if !errors.Is(err, streamErr) {
				t.Fatalf("Write error = %v, want the writer error %v", err, streamErr)
			}
			if n != tc.wantKept {
				t.Fatalf("Write n = %d, want the %d bytes accepted by the writer", n, tc.wantKept)
			}
			if spent := before - remainingBudget(limit); spent != min(tc.max, len(chunk)) {
				t.Fatalf("output-limit budget dropped by %d, want bytes read from the child", spent)
			}
		})
	}
}

// levelsLogger records every call by method, for the logAt fallback path.
type levelsLogger struct{ calls []string }

func (l *levelsLogger) Debug(msg string, _ ...any) { l.calls = append(l.calls, "DEBUG "+msg) }
func (l *levelsLogger) Error(msg string, _ ...any) { l.calls = append(l.calls, "ERROR "+msg) }
func (l *levelsLogger) Info(msg string, _ ...any)  { l.calls = append(l.calls, "INFO "+msg) }
func (l *levelsLogger) InfoContext(_ context.Context, msg string, _ ...any) {
	l.calls = append(l.calls, "INFO "+msg)
}

// DHF-TEST: keel/requirement-24
func TestLogAtFallsBackToNearestMethodAtOrBelowLevel(t *testing.T) {
	logger := &levelsLogger{}
	logAt(logger, slog.LevelDebug, "d")
	logAt(logger, slog.LevelInfo, "i")
	logAt(logger, slog.LevelWarn, "w")
	logAt(logger, slog.LevelError, "e")
	want := []string{"DEBUG d", "INFO i", "WARN w", "ERROR e"}
	if strings.Join(logger.calls, "|") != strings.Join(want, "|") {
		t.Fatalf("calls = %v, want %v", logger.calls, want)
	}
}

// DHF-TEST: keel/requirement-24
func TestOutputTailTruncatesLongLinesOnARuneBoundary(t *testing.T) {
	tail := &outputTail{}
	long := strings.Repeat("a", failureTailLineBytes-1) + "é" + "tail"
	tail.add("stderr", long, nil, 0)
	got := tail.lines()
	if len(got) != 1 {
		t.Fatalf("lines = %#v, want 1", got)
	}
	if !utf8.ValidString(got[0].data) || len(got[0].data) != failureTailLineBytes-1 {
		t.Fatalf("truncated data len = %d valid=%v, want %d bytes cut before the split rune",
			len(got[0].data), utf8.ValidString(got[0].data), failureTailLineBytes-1)
	}
	if got[0].truncated != uint64(len(long)-len(got[0].data)) {
		t.Fatalf("truncated = %d, want %d", got[0].truncated, len(long)-len(got[0].data))
	}
	var nilTail *outputTail
	nilTail.add("stdout", "x", nil, 0)
	if nilTail.lines() != nil {
		t.Fatal("nil tail must keep nothing")
	}
}

// DHF-TEST: keel/requirement-213, keel/ac-977
func TestCapturePrivateKeyFramingBeyondRetainedPrefix(t *testing.T) {
	for _, chunk := range []int{1, 7, 65536, 70000} {
		t.Run(strconv.Itoa(chunk), func(t *testing.T) {
			logger := &recordingProcessLogger{}
			w := &captureWriter{logger: logger, streamName: "stdout", tail: &outputTail{}}
			input := strings.Repeat(" ", 65536) + "-----BEGIN PRIVATE KEY-----\nAAAA\n" + strings.Repeat(" ", 65536) + "-----END PRIVATE KEY-----\nBBBB\n"
			for len(input) > 0 {
				n := min(chunk, len(input))
				mustWrite(t, w, input[:n])
				input = input[n:]
				if w.pending.Len() > 65536 {
					t.Fatal("pending line exceeded 64 KiB")
				}
			}
			w.flush()
			want := []string{"[REDACTED:overlong]", "[REDACTED:private_key]", "[REDACTED:overlong]", "BBBB"}
			if len(logger.lines) != len(want) {
				t.Fatalf("records = %d, want %d", len(logger.lines), len(want))
			}
			for i, line := range logger.lines {
				if line.data != want[i] {
					t.Errorf("line %d = %q, want %q", i, line.data, want[i])
				}
			}
		})
	}
}

type engineRecordingLogger struct {
	recordingProcessLogger
	engine *redact.Engine
}

func (l *engineRecordingLogger) Redactor() *redact.Engine { return l.engine }

// DHF-TEST: keel/requirement-210
func TestExpandedRedactionRuneBoundary(t *testing.T) {
	e, err := redact.NewBuilder().AddSecret("x", secret.New("abcdefgh")).Build()
	if err != nil {
		t.Fatal(err)
	}
	l := &engineRecordingLogger{engine: e}
	w := &captureWriter{logger: l, streamName: "stdout"}
	// cspell:disable-next-line -- secret followed by multibyte boundary fixture
	mustWrite(t, w, "abcdefghééé\xc3\n")
	if len(l.lines) != 1 || !utf8.ValidString(l.lines[0].data) {
		t.Fatalf("invalid UTF-8 record: %+v", l.lines)
	}
}

func (l *recordingProcessLogger) Warn(msg string, args ...any) { l.record("WARN", msg, args...) }
func (l *levelsLogger) Warn(msg string, args ...any)           { l.calls = append(l.calls, "WARN "+msg) }

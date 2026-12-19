package exec_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

type outputWriterFunc func([]byte) (int, error)

func (f outputWriterFunc) Write(p []byte) (int, error) { return f(p) }

// DHF-TEST: keel/requirement-203
func TestSharedValueWriterWithInterfaceField(t *testing.T) {
	for _, tc := range []struct {
		name string
		tag  any
	}{
		{"comparable", "tag"},
		{"slice", []byte{1}},
		{"nested_interface", struct{ Value any }{Value: []byte{1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var active atomic.Int32
			var overlap atomic.Bool
			var total atomic.Int32
			sink := outputWriterFunc(func(p []byte) (int, error) {
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				// Keep the first delivery in flight while the other stream is ready.
				time.Sleep(100 * time.Millisecond)
				total.Add(int32(len(p)))
				active.Add(-1)
				return len(p), nil
			})
			writer := struct {
				io.Writer
				Tag any
			}{Writer: &sink, Tag: tc.tag}
			var logs bytes.Buffer
			p, err := procexec.ProcessStart(context.Background(), procexec.Request{
				Program: "sh", Args: []string{"-c", "printf stdout & printf stderr >&2 & wait"},
				Stdout: writer, Stderr: writer, Logger: loggerWithTask(&logs),
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.Wait()
			if err != nil || result.ExitCode != 0 {
				t.Fatalf("result=%+v Wait=%v", result, err)
			}
			if overlap.Load() || total.Load() != 12 {
				t.Fatalf("overlap=%v bytes=%d", overlap.Load(), total.Load())
			}
			if ends := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_end"); len(ends) != 1 {
				t.Fatalf("END = %#v", ends)
			}
		})
	}
}

// DHF-TEST: keel/requirement-202, keel/ac-932, keel/ac-934
func TestProcessCaptureBoundaryAndSharedStreams(t *testing.T) {
	for _, tc := range []struct {
		script string
		want   string
		fail   bool
	}{{"printf abcde", "abcde", false}, {"printf abcdef", "abcde", true}, {"printf 'out\n' & printf 'err\n' >&2 & wait", "", false}} {
		limit := 5
		if tc.want == "" {
			limit = 8
		}
		c := procexec.NewCapture(limit)
		p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", tc.script}, Stdout: c, Stderr: c})
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Wait()
		if errors.Is(err, procexec.ErrOutputLimitExceeded) != tc.fail || (!tc.fail && err != nil) {
			t.Fatalf("Wait = %v, overflow=%v", err, tc.fail)
		}
		if tc.want != "" && c.String() != tc.want {
			t.Fatalf("capture = %q, want %q", c.String(), tc.want)
		}
		if tc.want == "" && c.String() != "out\nerr\n" && c.String() != "err\nout\n" {
			t.Fatalf("combined capture = %q", c.String())
		}
	}
}

// DHF-TEST: keel/requirement-203, keel/ac-936
func TestWriterFailureCancelsOnceAndReturnsFirstError(t *testing.T) {
	first := errors.New("first caller failure")
	second := errors.New("second caller failure")
	var calls atomic.Int32
	var logs bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	// stdout fails first. The cancel hook releases stderr, whose writer then
	// fails too. Both output-copy goroutines must finish with only one cancel.
	release := make(chan struct{})
	stderrEntered := make(chan struct{})
	// Distinct comparable pointers identify independent writers whose delivery
	// must overlap to exercise first-error ordering across streams.
	stdout := outputWriterFunc(func([]byte) (int, error) { <-stderrEntered; return 0, first })
	stderr := outputWriterFunc(func([]byte) (int, error) { close(stderrEntered); <-release; return 0, second })
	p, err := procexec.ProcessStart(ctx, procexec.Request{
		Program: "sh", Args: []string{"-c", "printf out; printf err >&2; exec sleep 10"},
		Stdout: &stdout,
		Stderr: &stderr,
		Logger: loggerWithTask(&logs),
		Configure: func(cmd *exec.Cmd) {
			original := cmd.Cancel
			cmd.Cancel = func() error {
				if calls.Add(1) == 1 {
					close(release)
				}
				return original()
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Wait()
	if !errors.Is(err, first) || calls.Load() != 1 {
		t.Fatalf("Wait = %v, cancels=%d", err, calls.Load())
	}
	ends := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_end")
	if len(ends) != 1 || ends[0]["kill_reason"] != "writer_error" {
		t.Fatalf("END = %#v", ends)
	}
}

// DHF-TEST: keel/requirement-203, keel/ac-935, keel/ac-936
func TestWriterFailureWinsOverSuccessfulExitAndShortWriteFails(t *testing.T) {
	for _, short := range []bool{false, true} {
		sentinel := errors.New("writer failed after exit")
		want := sentinel
		if short {
			want = io.ErrShortWrite
		}
		var logs bytes.Buffer
		p, err := procexec.ProcessStart(context.Background(), procexec.Request{
			Program: "sh", Args: []string{"-c", "printf done"}, Logger: loggerWithTask(&logs),
			Stdout: outputWriterFunc(func([]byte) (int, error) {
				// Let the child exit naturally before its writer reports failure.
				time.Sleep(50 * time.Millisecond)
				if short {
					return 0, nil
				}
				return 0, sentinel
			}),
		})
		if err != nil {
			t.Fatal(err)
		}
		result, err := p.Wait()
		if result.ExitCode != 0 || !errors.Is(err, want) {
			t.Fatalf("exit=%d Wait=%v, want 0/%v", result.ExitCode, err, want)
		}
		ends := recordsWithEvent(parseJSONLogRecords(t, logs.String()), "process_end")
		if len(ends) != 1 || ends[0]["kill_reason"] != "writer_error" || ends[0]["level"] != "ERROR" {
			t.Fatalf("END = %#v", ends)
		}
	}
}

// DHF-TEST: keel/requirement-203
func TestSharedCallerWriterSerializesBothStreams(t *testing.T) {
	var active atomic.Int32
	var overlap atomic.Bool
	var buf strings.Builder
	writer := outputWriterFunc(func(p []byte) (int, error) {
		if active.Add(1) != 1 {
			overlap.Store(true)
		}
		time.Sleep(time.Millisecond)
		n, err := buf.Write(p)
		active.Add(-1)
		return n, err
	})
	// Use a comparable pointer so both fields denote the same writer instance.
	p, err := procexec.ProcessStart(context.Background(), procexec.Request{
		Program: "sh", Args: []string{"-c", "printf stdout & printf stderr >&2 & wait"}, Stdout: &writer, Stderr: &writer,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(); err != nil {
		t.Fatal(err)
	}
	if overlap.Load() || (buf.String() != "stdout"+"stderr" && buf.String() != "stderr"+"stdout") {
		t.Fatalf("overlap=%v bytes=%q", overlap.Load(), buf.String())
	}
}

// DHF-TEST: keel/requirement-203
func TestVolumeCeilingAdmitsExactlyLimit(t *testing.T) {
	for _, script := range []string{"printf abcde", "printf abcdef"} {
		var output bytes.Buffer
		p, err := procexec.ProcessStart(context.Background(), procexec.Request{Program: "sh", Args: []string{"-c", script}, MaxOutputBytes: 5, Stdout: &output})
		if err != nil {
			t.Fatal(err)
		}
		_, err = p.Wait()
		if output.String() != "abcde" || (script == "printf abcde" && err != nil) || (script == "printf abcdef" && !errors.Is(err, procexec.ErrOutputLimitExceeded)) {
			t.Fatalf("script=%q capture=%q Wait=%v", script, output.String(), err)
		}
	}
}

// DHF-TEST: keel/requirement-203
func TestExplicitlyDisabledContextCancelRemainsDisabled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var output bytes.Buffer
	p, err := procexec.ProcessStart(ctx, procexec.Request{
		Stdout: &output, Program: "sh", Args: []string{"-c", "sleep 0.05; printf done"},
		Configure: func(cmd *exec.Cmd) { cmd.Cancel = nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	r, err := p.Wait()
	if err != nil || output.String() != "done" || r.ExitCode != 0 {
		t.Fatalf("disabled Cancel: result=%+v error=%v", r, err)
	}
}

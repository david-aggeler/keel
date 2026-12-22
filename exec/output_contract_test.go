package exec_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
)

type byteCounter int

func (c *byteCounter) Write(p []byte) (int, error) {
	*c += byteCounter(len(p))
	return len(p), nil
}

// DHF-TEST: keel/requirement-81, keel/ac-250, keel/ac-926
func TestNonPositiveVolumeLimitAllowsLargeOutput(t *testing.T) {
	for _, limit := range []int{0, -1} {
		for _, discard := range []bool{false, true} {
			t.Run(fmt.Sprintf("limit=%d/writer=%t", limit, discard), func(t *testing.T) {
				var writer io.Writer
				var count byteCounter
				if discard {
					writer = &count
				}
				p, err := procexec.ProcessStart(context.Background(), procexec.Request{
					Program: "sh", Args: []string{"-c", "head -c 68157440 /dev/zero"}, Stdout: writer, MaxOutputBytes: limit,
				})
				if err != nil {
					t.Fatal(err)
				}
				r, err := p.Wait()
				if err != nil || r.ExitCode != 0 {
					t.Fatalf("ExitCode = %d, Wait = %v", r.ExitCode, err)
				}
				if discard && count != 68157440 {
					t.Fatalf("writer received %d bytes, want 68157440", count)
				}
			})
		}
	}
}

// DHF-TEST: keel/requirement-81, keel/ac-249, keel/ac-252, keel/ac-886, keel/ac-927, keel/ac-931
func TestVolumeLimitCountsEveryStream(t *testing.T) {
	for _, shape := range []string{"writers", "nil-logger", "nil-silent", "combined"} {
		for _, size := range []int{6, 8} {
			t.Run(fmt.Sprintf("%s/%d", shape, size), func(t *testing.T) {
				var stdout, stderr, logs bytes.Buffer
				req := procexec.Request{Program: "sh", Args: []string{"-c", fmt.Sprintf("printf '%s'", strings.Repeat("x", size))}, MaxOutputBytes: 6}
				if shape == "writers" || shape == "combined" {
					req.Stdout, req.Stderr = &stdout, &stderr
				}
				if shape == "nil-logger" || shape == "writers" {
					req.Logger = loggerWithTask(&logs)
				}
				if shape == "combined" {
					req.Args = []string{"-c", "printf '" + strings.Repeat("x", size/2) + "'; printf '" + strings.Repeat("y", size/2) + "' >&2"}
				}
				var cancels atomic.Int32
				if size > 6 {
					req.Args[1] += "; while :; do :; done"
					req.Configure = func(cmd *exec.Cmd) {
						cmd.Cancel = func() error { cancels.Add(1); return cmd.Process.Kill() }
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				p, err := procexec.ProcessStart(ctx, req)
				if err != nil {
					t.Fatal(err)
				}
				r, err := p.Wait()
				if size == 6 {
					if err != nil || r.ExitCode != 0 {
						t.Fatalf("exact boundary: exit=%d err=%v", r.ExitCode, err)
					}
					if shape == "writers" && stdout.String() != "xxxxxx" {
						t.Fatalf("stdout=%q", stdout.String())
					}
					if shape == "combined" && (stdout.String() != "xxx" || stderr.String() != "yyy") {
						t.Fatalf("stdout/stderr=%q/%q", stdout.String(), stderr.String())
					}
				} else if !errors.Is(err, procexec.ErrOutputLimitExceeded) || !strings.Contains(err.Error(), "6") || !strings.Contains(err.Error(), "MaxOutputBytes") {
					t.Fatalf("overflow: Wait=%v", err)
				}
				if size > 6 && (cancels.Load() != 1 || r.ExitCode == 0 || ctx.Err() != nil) {
					t.Fatalf("overflow did not kill through cancel before deadline: cancels=%d exit=%d context=%v", cancels.Load(), r.ExitCode, ctx.Err())
				}
				if stdout.Len()+stderr.Len() > 6 {
					t.Fatalf("delivered more than six bytes")
				}
				if logs.Len() > 0 {
					for _, event := range []string{"process_start", "process_end"} {
						rows := recordsWithEvent(parseJSONLogRecords(t, logs.String()), event)
						if len(rows) != 1 || rows[0]["max_output_bytes"] != float64(6) {
							t.Fatalf("%s=%v", event, rows)
						}
						for _, key := range []string{"unbounded_tee", "capture_with_tee"} {
							if _, ok := rows[0][key]; ok {
								t.Errorf("unexpected %s", key)
							}
						}
					}
				}
			})
		}
	}
}

// DHF-TEST: keel/requirement-81, keel/ac-931
func TestOutputContractHasNoAlternateDeliveryFields(t *testing.T) {
	r := reflect.TypeOf(procexec.Result{})
	var names []string
	for i := 0; i < r.NumField(); i++ {
		names = append(names, r.Field(i).Name)
	}
	if strings.Join(names, ",") != "ExitCode,Duration,KillReason,StdoutBytes,StderrBytes" {
		t.Fatalf("Result fields = %v", names)
	}
	q := reflect.TypeOf(procexec.Request{})
	for _, name := range []string{"CaptureWithTee", "UnboundedTee"} {
		if _, ok := q.FieldByName(name); ok {
			t.Errorf("Request still exposes %s", name)
		}
	}
}

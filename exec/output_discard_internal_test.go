package exec

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"testing"

	logging "github.com/david-aggeler/keel/log"
)

// DHF-TEST: keel/requirement-150, keel/ac-949
func TestUnobservedStreamsDoNotUsePipes(t *testing.T) {
	var typedNil *slog.Logger
	for _, shape := range []string{"nil", "typed-nil", "logger", "limit", "stdout", "stderr"} {
		t.Run(shape, func(t *testing.T) {
			req := Request{Program: "sh", Args: []string{"-c", "printf 'out\n'; printf 'err\n' >&2"}}
			switch shape {
			case "typed-nil":
				req.Logger = typedNil
			case "logger":
				req.Logger = logging.Discard()
			case "limit":
				req.MaxOutputBytes = 1024
			case "stdout":
				req.Stdout = io.Discard
			case "stderr":
				req.Stderr = io.Discard
			}
			p, err := ProcessStart(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			r, err := p.Wait()
			if err != nil || r.ExitCode != 0 {
				t.Fatalf("exit=%d err=%v", r.ExitCode, err)
			}
			both := shape == "logger" || shape == "limit"
			if (p.cmd.Stdout != nil) != (both || shape == "stdout") || (p.cmd.Stderr != nil) != (both || shape == "stderr") {
				t.Fatalf("unexpected command streams: stdout=%T stderr=%T", p.cmd.Stdout, p.cmd.Stderr)
			}
		})
	}
}

// DHF-TEST: keel/requirement-150, keel/ac-949
func TestNilRequestWritersDiscardConfiguredStreams(t *testing.T) {
	for _, limit := range []int{0, -1} {
		for _, stream := range []string{"stdout", "stderr", "both"} {
			t.Run(fmt.Sprintf("%s/%d", stream, limit), func(t *testing.T) {
				var configured bytes.Buffer
				p, err := ProcessStart(context.Background(), Request{
					Program: "sh", Args: []string{"-c", "printf out; printf err >&2; exit 7"}, MaxOutputBytes: limit,
					Configure: func(cmd *exec.Cmd) {
						if stream != "stderr" {
							cmd.Stdout = &configured
						}
						if stream != "stdout" {
							cmd.Stderr = &configured
						}
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				r, err := p.Wait()
				if err == nil || r.ExitCode != 7 {
					t.Fatalf("exit=%d err=%v", r.ExitCode, err)
				}
				if configured.Len() != 0 {
					t.Errorf("configured writer received discarded output: %q", configured.String())
				}
				if p.cmd.Stdout != nil || p.cmd.Stderr != nil {
					t.Errorf("unobserved streams must be nil: stdout=%T stderr=%T", p.cmd.Stdout, p.cmd.Stderr)
				}
			})
		}
	}
}

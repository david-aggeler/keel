package exec

import (
	"context"
	"io"
	"log/slog"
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

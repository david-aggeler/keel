package exec_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	procexec "github.com/david-aggeler/keel/exec"
	"github.com/david-aggeler/keel/exec/claude"
	"github.com/david-aggeler/keel/exec/codex"
)

const (
	memtestLineBytes = 16 * 1024
	// B allows runtime/GC noise, but is far below either default volume.
	memtestStreamBound  = 8 * 1024 * 1024
	memtestCaptureLimit = 8 * 1024 * 1024
	// M includes temporary growth buffers awaiting collection and runtime noise.
	memtestCaptureMargin = 16 * 1024 * 1024
)

func requireMemtest(t *testing.T) {
	t.Helper()
	if os.Getenv("KEEL_EXEC_MEMTEST") != "1" {
		t.Skip("on-demand heap diagnostic; run just exec-memtest")
	}
}

func memtestVolume(t *testing.T) int64 {
	t.Helper()
	if raw := os.Getenv("KEEL_EXEC_MEMTEST_BYTES"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 4 {
			t.Fatalf("KEEL_EXEC_MEMTEST_BYTES must be a decimal byte count >= 4, got %q", raw)
		}
		return n
	}
	return 1 << 30
}

// memtestHeap samples the parent only. Include a final sample before releasing
// caller-held output. Joining the sampler prevents interference between cases.
func memtestHeap(t *testing.T, volume, lines int64, bound uint64, run func()) uint64 {
	t.Helper()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	baseline := stats.HeapInuse
	stop, done := make(chan struct{}), make(chan uint64, 1)
	started := time.Now()
	go func() {
		peak := baseline
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				runtime.ReadMemStats(&stats)
				peak = max(peak, stats.HeapInuse)
			case <-stop:
				runtime.ReadMemStats(&stats)
				done <- max(peak, stats.HeapInuse)
				return
			}
		}
	}()
	// Also stop on Fatal/Goexit from run, so failures cannot leak a sampler.
	var growth uint64
	func() {
		defer func() {
			close(stop)
			peak := <-done
			growth = peak - baseline
			t.Logf("volume_target_bytes=%d line_target_count=%d baseline=%d peak=%d growth=%d bound=%d elapsed=%s sample_interval=1ms", volume, lines, baseline, peak, growth, bound, time.Since(started))
			if growth >= bound {
				t.Errorf("peak heap growth %d must be less than %d bytes", growth, bound)
			}
		}()
		run()
	}()
	return growth
}

func memtestChildEnv(volume int64, mode string) []string {
	return append(os.Environ(), "KEEL_EXEC_MEMTEST_CHILD="+mode, "KEEL_EXEC_MEMTEST_CHILD_BYTES="+strconv.FormatInt(volume, 10))
}

func memtestVisibleLines(volume int64) int64 {
	lines := volume / memtestLineBytes
	// A one-byte remainder is only a newline. Blank lines produce no log record.
	if volume%memtestLineBytes > 1 {
		lines++
	}
	return lines
}

// The handler accepts every level, so per-line record creation is exercised;
// it retains only a count, never record data or attributes.
type memtestHandler struct{ lines atomic.Int64 }

func (*memtestHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *memtestHandler) Handle(_ context.Context, r slog.Record) error {
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "event_type" && a.Value.String() == "process_output" {
			h.lines.Add(1)
		}
		return true
	})
	return nil
}
func (h *memtestHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *memtestHandler) WithGroup(string) slog.Handler      { return h }

// DHF-TEST: keel/requirement-81, keel/ac-928
func TestExecMemtestStream(t *testing.T) {
	requireMemtest(t)
	volume := memtestVolume(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, shape := range []struct {
		name   string
		writer io.Writer
	}{{"nil", nil}, {"discard", io.Discard}} {
		t.Run(shape.name, func(t *testing.T) {
			var growths []uint64
			for _, n := range []int64{volume / 4, volume} {
				t.Run(strconv.FormatInt(n, 10), func(t *testing.T) {
					h := &memtestHandler{}
					lines := n / memtestLineBytes
					if n%memtestLineBytes != 0 {
						lines++
					}
					growths = append(growths, memtestHeap(t, n, lines, memtestStreamBound, func() {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
						defer cancel()
						p, err := procexec.Start(ctx, procexec.Request{
							Program: exe, Args: []string{"-test.run=^TestExecMemtestChild$"},
							Env: procexec.NewEnv().SetEntries(memtestChildEnv(n, "stream")...), Stdout: shape.writer,
							Logger: slog.New(h), MaxOutputBytes: 0,
						})
						if err != nil {
							t.Fatal(err)
						}
						result, err := p.Wait()
						if err != nil || result.ExitCode != 0 {
							t.Fatalf("Wait: result=%+v err=%v", result, err)
						}
						if got, want := h.lines.Load(), memtestVisibleLines(n); got != want {
							t.Errorf("logged lines=%d, want %d", got, want)
						}
					}))
				})
			}
			if len(growths) == 2 {
				difference := max(growths[0], growths[1]) - min(growths[0], growths[1])
				t.Logf("volume growth difference=%d bound=%d", difference, memtestStreamBound)
				if difference >= memtestStreamBound {
					t.Errorf("heap growth depends on volume: difference=%d", difference)
				}
			}
		})
	}
}

// DHF-TEST: keel/requirement-81, keel/ac-928
func TestExecMemtestStreamBoundaries(t *testing.T) {
	requireMemtest(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		volume int64
		logged int64
	}{
		{1, 0}, {2, 1}, {4, 1},
		{16383, 1}, {16384, 1}, {16385, 1}, {16386, 2},
		{65537, 4}, {65540, 5},
	} {
		t.Run(strconv.FormatInt(tc.volume, 10), func(t *testing.T) {
			if got := memtestVisibleLines(tc.volume); got != tc.logged {
				t.Errorf("expected visible lines=%d, want %d", got, tc.logged)
			}
			var output bytes.Buffer
			h := &memtestHandler{}
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			p, err := procexec.Start(ctx, procexec.Request{
				Program: exe, Args: []string{"-test.run=^TestExecMemtestChild$"},
				Env: procexec.NewEnv().SetEntries(memtestChildEnv(tc.volume, "stream")...), Stdout: &output,
				Logger: slog.New(h), MaxOutputBytes: 0,
			})
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.Wait()
			if err != nil || result.ExitCode != 0 {
				t.Fatalf("Wait: result=%+v err=%v", result, err)
			}
			if int64(output.Len()) != tc.volume {
				t.Fatalf("written bytes=%d, want %d", output.Len(), tc.volume)
			}
			for i, b := range output.Bytes() {
				want := byte('x')
				if (i+1)%memtestLineBytes == 0 || i == output.Len()-1 {
					want = '\n'
				}
				if b != want {
					t.Fatalf("output byte %d=%q, want %q", i, b, want)
				}
			}
			if got := h.lines.Load(); got != tc.logged {
				t.Errorf("logged lines=%d, want %d", got, tc.logged)
			}
		})
	}
}

// DHF-TEST: keel/requirement-81, keel/ac-929
func TestExecMemtestCapture(t *testing.T) {
	requireMemtest(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const volume = 4 * memtestCaptureLimit
	var capture *procexec.Capture
	memtestHeap(t, volume, volume/memtestLineBytes, memtestCaptureLimit+memtestCaptureMargin, func() {
		capture = procexec.NewCapture(memtestCaptureLimit)
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		p, err := procexec.Start(ctx, procexec.Request{
			Program: exe, Args: []string{"-test.run=^TestExecMemtestChild$"},
			Env: procexec.NewEnv().SetEntries(memtestChildEnv(volume, "stream")...), Stdout: capture,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := p.Wait(); !errors.Is(err, procexec.ErrOutputLimitExceeded) {
			t.Fatalf("Wait = %v, want ErrOutputLimitExceeded", err)
		}
		if capture.Len() != memtestCaptureLimit {
			t.Errorf("capture Len=%d, want %d", capture.Len(), memtestCaptureLimit)
		}
		t.Logf("retained_bytes=%d capture_limit=%d margin=%d (child stopped on overflow; volume is offered target)", capture.Len(), memtestCaptureLimit, memtestCaptureMargin)
	})
	runtime.KeepAlive(capture)
}

// DHF-TEST: keel/requirement-81, keel/ac-494
func TestExecMemtestAdapters(t *testing.T) {
	requireMemtest(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Adapters retain raw and decoded events. Allow temporary decoder storage
	// and garbage awaiting GC as well as their charged live output budget.
	const budget = 8 * 1024 * 1024
	const bound = 2*budget + memtestStreamBound
	const volume = 4 * budget
	bin := retentionStub(t, "exec '"+strings.ReplaceAll(exe, "'", "'\\''")+"' -test.run=^TestExecMemtestChild$\n")
	for _, adapter := range []struct {
		name string
		run  func(context.Context, []string) (bool, error)
	}{
		{"claude", func(ctx context.Context, env []string) (bool, error) {
			r, err := claude.Run(ctx, claude.Request{PermissionMode: claude.PermissionModeDontAsk, MaxTurns: 4, Timeout: time.Minute, Prompt: "heap diagnostic", Bin: bin, OutputBudgetBytes: budget, Env: procexec.NewEnv().SetEntries(env...)})
			return r == nil, err
		}},
		{"codex", func(ctx context.Context, env []string) (bool, error) {
			r, err := codex.Run(ctx, codex.Request{Timeout: time.Minute, Prompt: "heap diagnostic", Bin: bin, OutputBudgetBytes: budget, Env: procexec.NewEnv().SetEntries(env...)})
			return r == nil, err
		}},
	} {
		t.Run(adapter.name, func(t *testing.T) {
			memtestHeap(t, volume, volume/memtestLineBytes, bound, func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				nilResult, err := adapter.run(ctx, memtestChildEnv(volume, "events"))
				if !nilResult || !errors.Is(err, procexec.ErrOutputLimitExceeded) {
					t.Fatalf("nil Result=%v err=%v; want nil Result and ErrOutputLimitExceeded", nilResult, err)
				}
				t.Logf("adapter_budget=%d (child stopped on overflow; volume is offered target)", budget)
			})
		})
	}
}

// TestExecMemtestChild re-executes only when explicitly selected by the parent.
// It allocates one line regardless of the requested volume and exits without
// the Go test harness's PASS trailer contaminating the stream.
func TestExecMemtestChild(t *testing.T) {
	requireMemtest(t)
	mode := os.Getenv("KEEL_EXEC_MEMTEST_CHILD")
	if mode == "" {
		t.Skip("helper process only")
	}
	volume, err := strconv.ParseInt(os.Getenv("KEEL_EXEC_MEMTEST_CHILD_BYTES"), 10, 64)
	if err != nil || volume <= 0 {
		os.Exit(2)
	}
	line := bytes.Repeat([]byte("x"), memtestLineBytes)
	switch mode {
	case "events":
		prefix := []byte(`{"type":"result","result":"`)
		copy(line, prefix)
		copy(line[len(line)-3:], "\"}\n")
	case "stream":
		line[len(line)-1] = '\n'
	default:
		os.Exit(2)
	}
	for remaining := volume; remaining > 0; {
		n := int(min(int64(len(line)), remaining))
		if n < len(line) {
			line[n-1] = '\n'
		}
		written, err := os.Stdout.Write(line[:n])
		if err != nil || written != n {
			os.Exit(3)
		}
		remaining -= int64(n)
	}
	os.Exit(0)
}

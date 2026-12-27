# keel

Shared Go foundation for logging, redaction, process execution, CLI structure,
git worktrees, and VS Code test-bridge tooling, consumed by downstream Go
services. One public module, one tag, one version:

```
go get github.com/david-aggeler/keel
```

## Purpose

For whatever reason, LLMs in 2026 are still struggling in some areas, and I'm
using these base libraries in my other projects. keel covers the
infrastructure concerns every one of those projects needs and that agents
keep getting subtly wrong: logging, secret redaction, CLI structure, subprocess
handling, and git worktree management. The code here is close to 100% AI
generated.

### Logging

An opinionated implementation: one logger, several sinks, all sharing the
same redaction path and severity vocabulary.

- Console: plain text
- Console: sparse AI — minimal progress noise, but a precise log pointer on error
- Console: full JSON records
- File: plain text and JSONL
- OpenTelemetry: optional OTLP export target via `log/otel` — importing it is
  what opts you into the OpenTelemetry SDK dependency; the core stays
  dependency-free

Plain-text console for a child that fails. Child output lines are Debug on
both streams, so the default console hides them. The non-zero exit is what
raises the severity: the output tail is replayed at Error, each line naming
its program, and then the END record is written:

```
21:00:53 INFO  process start event_type=process_start program=sh command_line=sh -c "…" working_dir=/projects/keel
21:00:53 ERROR  process output tail event_type=process_output_tail stream=stderr data=child stderr line program=sh
21:00:53 ERROR  process end event_type=process_end exit_code=1 elapsed_ms=0 output_tail_lines=1
```

Sparse-AI console — compact records that lead with the event time, and errors
carry an exact file+line pointer into the run's `.jsonl` log:

```json
{"ts":"2026-07-12T21:00:59.412871Z","level":"INFO","event":"process_start","message":"process start","fields":{"program":"sh","service":"keel-demo"}}
{"ts":"2026-07-12T21:00:59.418207Z","level":"ERROR","event":"log","message":"keel-demo failed","fields":{"err":{"exit_code":4,"log_file":".logs/20260712T190059Z.jsonl","start_line":13,"hint":"inspect .logs/20260712T190059Z.jsonl from line 13"}}}
```

### Redaction

`keel/redact` provides one redaction engine shared across logging and
subprocess execution. `keel/log` (via `Config.Redactor`, defaulting to
`redact.Default()`) and `keel/exec` (command lines and streamed child output)
scrub text through the same path, so callers do not hand-scrub strings before
logging or spawning commands.

- **Default engine (`redact.Default`)**: an immutable, concurrent-safe engine
  with built-in rules covering URL user info (`url_password`, `url_token_user`,
  `url_token`), `password`/`sslpassword`, `token`/`access_token`, and
  `api_key`/`api-key`/`apikey` parameters, `Bearer` credentials,
  `Authorization`/`Proxy-Authorization` and `Cookie`/`Set-Cookie` headers, JSON
  credential members, PEM private keys, and token shapes (GitHub, GitLab,
  Anthropic, OpenAI, AWS access key IDs, Google API keys, Slack, Stripe, npm,
  PyPI, Hugging Face, JWT, and bcrypt).
- **Custom engines (`redact.NewBuilder`)**: register known secret values
  (`AddSecret`, `AddSecretURL`, `AddBasicAuth`, `AddConfig`), stable name/path aliases
  (`AddAlias`, often paired with stable keyed replacements from
  `redact.Pseudonym`), and consumer-defined `Rule` patterns (`AddRule`), then
  call `Build` to produce an immutable `*redact.Engine`.
- **Stream redaction (`Engine.NewWriter`)**: wraps an `io.Writer` in a
  line-oriented `*redact.Writer` that masks complete lines before forwarding
  them (replacing unfinished lines over 64 KiB with `[REDACTED:overlong]`).
- **Structured credentials (`keel/secret`)**:
  - `secret.Value` (`New`, `LookupEnv`, `ReadFile`, `ParseBearer`, `Matches`,
    `ApplyBearer`, `ApplyBasic`) holds one secret. Every `fmt`, `log/slog`,
    text, and JSON rendering is `[REDACTED]` (or empty when unset), also to
    reflection-based printers. The cleartext leaves a carrier only through
    `Use`, which lends a copy that is cleared after the callback, or through the
    write-only `Cleartext` form, which keel/log masks as `[REDACTED:cleartext]`.
  - `secret.URL` (`ParseURL`, `WithSecretQueryKeys`, `WithMaskedQuery`,
    `WithMaskedAuthority`, `Host`) renders a URL with its credentials masked,
    preserving every other byte; `secret.NewURLBuilder` builds one from parts.
    Every loader refuses input that contains a redaction marker.
  - `exec.Env` (`SetSecret`, `SetSecretURL`, `SetGitCredential`) passes typed
    secrets into child processes while masking them in logged command lines and
    output. `SetGitCredential` delivers a host credential to `git` over a
    one-shot pipe file descriptor via `GIT_CONFIG_*` helper variables — never in
    an environment variable or command-line argument (Unix only; requires
    `git` 2.31+, `sh`, and `cat`).
  - `exec.Request.SecretStdin` writes a `secret.Value` to the child's stdin and
    masks it in the run as `[REDACTED:stdin]`; it is exclusive with `Stdin`.
- **Verification and testing**: `secret/secretcheck` (`NoCleartextAccess`,
  `NoCleartextAccessIn`) proves in a single `go test` that `Use`, `Cleartext`,
  `ApplyBearer`, and `ApplyBasic` of a carrier are referenced only at
  explicitly allowed places. `redact/redacttest` (`Variants`, `WriteVariants`,
  `CleanLines`, `Sweep`) is an independent canary test kit that writes multiple
  encodings of test values, supplies precision baselines, and sweeps output
  files (including gzip-compressed files) for leaks.

### CLI

CLIs are currently one of the strongest interfaces for LLMs to work with, so
a structured way to declare commands, flags, and generated help text is
essential. Consumers describe their CLI as a tree of command specs; dispatch,
flag validation, and rendered help all come from that single model.
A command that has subcommands is a group: invoked bare, it shows its help. A
command can also set `HelpCategory`, a display-only label that lists it under a
heading among its siblings in its parent's help and appears as `help_category`
in `--help-json`. It never changes dispatch, parsing, or the command path.

Plain-text help (`keel-demo --help`):

```
keel-demo runs the log and exec showcase.

Usage:
  keel-demo [--mode human|ai|json]
  keel-demo help [command]

Global flags:
  --mode human|ai|json
      Console mode. (default human)

Commands:
  workflow  Parent command with nested help.
```

The same help in JSON mode (`keel-demo --mode json --help`) arrives as a
single machine-readable record:

```json
{"ts":"2026-07-12T21:01:06+02:00","level":"INFO","msg":"keel-demo help","service":"keel-demo","event_type":"help","command":"keel-demo","help":"keel-demo runs the log and exec showcase.\n\nUsage:\n  keel-demo [--mode human|ai|json]\n…","mode":"json"}
```

### Process Management

Ties closely with logging: every subprocess launch gets uniform START/END
lifecycle records, proper stdout/stderr handling, and log-line filtering
designed to stay token-efficient for LLM consumers.

### Worktrees

`keel/worktree` manages the git worktree lifecycle with git-only concepts:
`Manager.Up` refuses a checkout it does not own, `Manager.Down` gates removal
on inspectable working-tree state rather than merge status (naming every
blocking path or commit), `State` and `Compare` provide read-only reports, and
`DeleteBranch`/`ForceDeleteBranch` handle branch removal separately.
`worktree/replicate` resolves replication config into neutral
`worktree.ReplicateItem` entries without importing a YAML decoder.

## Requirements

Dev-process records (requirements, change requests, epics) live outside the repo.

## License

Apache-2.0 — see [LICENSE](LICENSE).

## Packages

| Package | Import path | What it is |
|---|---|---|
| `(root)` | `github.com/david-aggeler/keel` | Module-level version-of-record (`Version`, `Semver`, `BuildNumber`). |
| `log` | `github.com/david-aggeler/keel/log` | Structured logging over `log/slog`: console (`CLIProfile`, `ServiceProfile`, sparse-AI, human, JSON) and rolling text/JSONL file sinks sharing one redaction path and severity vocabulary, build identity, metrics, and `OperationalError`. |
| `log/logtest` | `github.com/david-aggeler/keel/log/logtest` | Optional test capture `slog.Handler` (`Capture`) for inspecting emitted log records in tests. |
| `log/otel` | `github.com/david-aggeler/keel/log/otel` | Optional OpenTelemetry log exporter bridge (OTLP). Quarantined sibling: only importing it pulls in the OpenTelemetry SDK; core `log` stays dependency-free. |
| `log/recent` | `github.com/david-aggeler/keel/log/recent` | Optional in-memory recent-log tail `slog.Handler` with level-based retention policy. |
| `log/retention` | `github.com/david-aggeler/keel/log/retention` | Age, size, and compression retention policies (`Apply`, `Plan`, `Gzip`, writer locks) for sets of finished log files. |
| `secret` | `github.com/david-aggeler/keel/secret` | Opaque credential carriers (`Value`, `URL`, `URLBuilder`), the write-only `Cleartext` form, marker-refusing loaders (`New`, `LookupEnv`, `ReadFile`, `ParseURL`, `ParseBearer`), header setters, and the experimental `TokenExchanger` boundary. |
| `secret/secretcheck` | `github.com/david-aggeler/keel/secret/secretcheck` | Test check (`NoCleartextAccess`, `NoCleartextAccessIn`) proving `Use`, `Cleartext`, `ApplyBearer`, and `ApplyBasic` of a carrier are referenced only at allowed places in a consumer module. |
| `redact` | `github.com/david-aggeler/keel/redact` | High-performance redaction engine (`Default`, `NewBuilder`, `Engine`, line-oriented `Writer`, `Check`, `Find`), registration of `secret.Value` and `secret.URL` carriers (`AddSecret`, `AddSecretURL`, `AddConfig`), and keyed pseudonyms (`Pseudonym`). |
| `redact/redacttest` | `github.com/david-aggeler/keel/redact/redacttest` | Independent redaction canary test kit (`Variants`, `WriteVariants`, `CleanLines`, `Sweep`, including gzip-compressed files). |
| `exec` | `github.com/david-aggeler/keel/exec` | `Start` — the single seam for launching subprocesses with uniform lifecycle observability (START, streamed output, failure tail, END), bounded capture, structured secret environments (`Env`), secret stdin (`Request.SecretStdin`), and `DecideCLIOutcome`. |
| `exec/claude` | `github.com/david-aggeler/keel/exec/claude` | Adapter for headless `claude -p` invocations: required closed `PermissionMode` (`dontAsk`, `bypassPermissions`; `auto` gated) always on argv, required `MaxTurns` and `Timeout`, streaming JSON output, usage/cost/turn metrics, permission denials, stub-tested. |
| `exec/agy` | `github.com/david-aggeler/keel/exec/agy` | Adapter for headless `agy -p` invocations: required closed `Mode` (`auto`, `accept-edits`; `bypass` gated) always on argv, required `Timeout`, stream-JSON decode, result status and denied actions into the shared outcome, `AGY_ERROR` decode, token-free `Preflight` (`usage --json`, `models`), SIGTERM graceful cancel, multi-turn `StartSession` over stdin (one outstanding turn, per-turn deltas, determinate session end), stub-tested. |
| `exec/codex` | `github.com/david-aggeler/keel/exec/codex` | Adapter for headless `codex exec --json` invocations: prompt in, streaming JSONL events out, thread id, determinate result/error contract, stub-tested. |
| `exec/agent` | `github.com/david-aggeler/keel/exec/agent` | One `Agent` interface (`Name`, `Capabilities`, `Version`, `Preflight`, `Run`) over `exec/claude`, `exec/codex` and `exec/agy` (`NewClaude`, `NewCodex`, `NewAgy`): a closed set of twelve capabilities with a committed per-CLI matrix, a required closed `Permission` (`auto`, `bypass`) mapped to one native value per agent, refusals before spawn (`ErrUnsupported`), START `capabilities`/`permission`/`permission_native`, normalized `Usage`, and `Result.Native`. See [exec/agent](#execagent). |
| `cli` | `github.com/david-aggeler/keel/cli` | Shared command tree (`CommandSpec`), global flag parsing (`Start`), dispatch, generated help, and `UsageError` contract for first-party developer CLIs. |
| `term` | `github.com/david-aggeler/keel/term` | Terminal capability detection (per-stream ioctl TTY probes, live terminal size) and `NO_COLOR`/policy precedence for color, animation, and prompting. |
| `lock` | `github.com/david-aggeler/keel/lock` | Process-scoped named file locks (`Acquire`, `AcquireSet`, `ModeExclusive`/`ModeShared` modes, wait timeout errors). |
| `worktree` | `github.com/david-aggeler/keel/worktree` | Git worktree lifecycle: ownership-checked `Up`, working-tree-gated `Down` (naming every blocking path or commit), read-only `State` and `Compare` reports, and separate safe-delete branch removal. |
| `worktree/replicate` | `github.com/david-aggeler/keel/worktree/replicate` | Resolves `keel.worktree.replicate` configuration structs into neutral `worktree.ReplicateItem` values without importing a YAML decoder. |
| `vscode` | `github.com/david-aggeler/keel/vscode` | Consumer-neutral core of the VS Code test-runner bridge: discovery, desired-state, and run-event wire types, schemas, and projection engine (`WorkspaceProfile`). |
| `testbridge` | `github.com/david-aggeler/keel/testbridge` | Reusable devtool side of the VS Code test bridge contract: canonical `cli.CommandSpec` tree, protocol JSON emission, config helpers, run event streaming, and run-lock serialization. |

### Layering

Direct import edges between public keel packages:

- `redact` → `secret`
- `log/retention` → `lock`
- `log` → `redact`, `secret`, `term`, `log/retention`
- `cli` → `log`, `term`
- `exec` → `log`, `redact`, `secret`
- `exec/agy`, `exec/claude`, `exec/codex` → `exec`, `log`
- `exec/agent` → `exec`, `exec/agy`, `exec/claude`, `exec/codex`
- `worktree` → `exec`
- `worktree/replicate` → `worktree`
- `testbridge` → `cli`, `vscode`

Standalone public packages (import no other keel package): root `keel`,
`secret`, `secret/secretcheck`, `lock`, `term`, `log/logtest`, `log/recent`,
`log/otel`, `redact/redacttest`, and `vscode`. `secret` is the leaf below
`redact`, `log`, and `exec`: it imports only the standard library and internal
keel helpers.

No external dependencies appear in any public package except `log/otel` (which
pulls in the OpenTelemetry SDK), and the module has no `replace` directives.

### exec/agent

`exec/agent` is the consumer entry point over the three CLI adapters
(keel/requirement-232). Each agent declares a static capability set; the
committed matrix is keyed by agent name and the verified CLI version
(`claude.VerifiedVersion`, `codex.VerifiedVersion`, `agy.VerifiedVersion`).

| Capability | claude | codex | agy |
|---|---|---|---|
| `turn_limit` | yes | no | no |
| `cost_report` | yes | no | no |
| `limit_telemetry` | yes | no | no |
| `quota_preflight` | yes | yes | yes |
| `auth_preflight` | yes | yes | no |
| `denial_report` | yes | yes | yes |
| `tool_allow_list` | yes | no | yes |
| `resume` | no | no | no |
| `structured_output` | no | no | yes |
| `graceful_cancel` | yes | yes | yes |
| `multi_turn` | no | no | yes |
| `inference_probe` | no | no | no |

`Run` refuses before any process starts, in this order: a set field whose
capability the agent does not declare (`MaxTurns`, `AllowedTools`, `Resume`,
`JSONSchema`; `agent.ErrUnsupported` naming the capability), a missing or
invalid required field (`Prompt`, `Permission`, `Timeout`, and `MaxTurns` on a
`turn_limit` agent), and a `Permission` mapping that is not enabled
(`agent.ErrUnsupported` naming `permission` and the value).

| Agent | `auto` | `bypass` |
|---|---|---|
| claude | `--permission-mode auto` (gated) | `--permission-mode bypassPermissions` |
| codex | `--approve-for-me` (gated) | `--dangerously-bypass-approvals-and-sandbox` |
| agy | `--mode auto` | `--mode auto --dangerously-skip-permissions` (gated) |

keel selects no sandbox and no network policy. The mapping from the native
adapter fields to the facade fields is the migration table of the gold
record keel/interface_spec-2.

## Keel Test Bridge (VSIX)

`vsix/` holds the Keel Test Bridge, a VS Code extension that surfaces keel's
devtool test protocol in the VS Code Testing UI, backed on the Go side by the
`vscode` and `testbridge` packages. It activates only when a workspace contains
`.vscode/test-bridge.json` and is versioned in lockstep with the Go module —
one tag covers both. Each release attaches the built `.vsix` as a GitHub
release asset.

## Usage

Condensed from the runnable `example_test.go` files and package tests —
see those for the full, tested versions.

### Logging

```go
import logging "github.com/david-aggeler/keel/log"

logger, err := logging.New(logging.Config{Service: "demo", Console: logging.ConsoleJSON})
if err != nil {
    // handle
}
logger.Info("service starting", "port", 8080)

// With returns a derived logger that stamps the given attributes on
// every subsequent record.
reqLog := logger.With("request_id", "r-42")
reqLog.Info("handling request")
```

### Redaction

Engine, registered values, aliases, consumer rules, line-oriented `Writer`, and
shared logger wiring:

```go
import (
    "bytes"
    "io"

    logging "github.com/david-aggeler/keel/log"
    "github.com/david-aggeler/keel/redact"
    "github.com/david-aggeler/keel/secret"
)

// Default masks built-in credential forms without modifying clean input.
masked := redact.Default().RedactString(rawLine)
_ = masked

// Register known secrets, keyed aliases, and consumer rules via NewBuilder.
token := secret.New("example-token")
key := secret.New("example-signing-key-0123456789")
alias, err := redact.Pseudonym(key, "user", "alice")
if err != nil {
    // handle
}
engine, err := redact.NewBuilder().
    AddSecret("service_token", token).
    AddAlias("alice", alias).
    AddRule(redact.Rule{ID: "acme_id", Trigger: "acme_", Pattern: `acme_[0-9]{6}`}).
    Build()
if err != nil {
    // handle
}

// Wrap any io.Writer to scrub line-oriented output; Close flushes partial lines.
var buf bytes.Buffer
rw := engine.NewWriter(&buf)
_, _ = io.WriteString(rw, "operator alice connected\n")
_ = rw.Close()

// Supply the engine to keel/log; keel/exec redacts through the same logger path.
logger, err := logging.New(logging.Config{Service: "demo", Redactor: engine})
```

Structured credentials (`secret.Value`, `secret.URL`, `exec.Env` including
`SetGitCredential`, and `Request.SecretStdin`):

```go
import (
    "net/http"

    procexec "github.com/david-aggeler/keel/exec"
    "github.com/david-aggeler/keel/redact"
    "github.com/david-aggeler/keel/secret"
)

// ParseBearer returns an opaque Value; ApplyBearer/ApplyBasic populate headers
// without formatting the raw value into logs or JSON.
tok, ok := secret.ParseBearer(authHeader)
if ok {
    req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.invalid", nil)
    _ = tok.ApplyBearer(req.Header)
    _ = tok.ApplyBasic(req.Header, "bot") // alternative Basic-auth header
    // Use lends the cleartext to one callback and clears the copy afterwards.
    _ = tok.Use(func(cleartext []byte) error { return sign(cleartext) })
}

// ParseURL keeps scheme, host, and path readable while masking credentials.
dsn, err := secret.ParseURL(rawDSN)
if err != nil {
    // handle
}

// Register the carriers of a configuration value with the engine of a logger.
engine, err := redact.NewBuilder().AddConfig(&cfg).Build()
if err != nil {
    // handle
}

// Pass typed secrets to child processes. SetGitCredential feeds git over a
// one-shot pipe file descriptor on Unix — never in env or argv.
gitToken := secret.New("example-token")
env := procexec.NewEnv().
    Inherit("PATH").
    SetSecret("API_TOKEN", tok).
    SetSecretURL("DATABASE_URL", dsn).
    SetGitCredential("https://git.example.invalid", "bot", gitToken)

proc, err := procexec.Start(ctx, procexec.Request{
    Program: "git",
    Args:    []string{"ls-remote", "https://git.example.invalid/org/repo.git"},
    Env:     env,
    Logger:  logger,
})

// SecretStdin writes the secret to the child's stdin and masks it in the run.
password := secret.New("example-password")
proc, err = procexec.Start(ctx, procexec.Request{
    Program:     "psql",
    SecretStdin: &password,
    Logger:      logger,
})
```

Checking cleartext access boundaries (`secret/secretcheck`) and running canary
leak sweeps (`redact/redacttest`) in tests:

```go
import (
    "testing"

    "github.com/david-aggeler/keel/redact/redacttest"
    "github.com/david-aggeler/keel/secret/secretcheck"
)

func TestCleartextAccess(t *testing.T) {
    // Fails if any non-test code outside the allowed entries references Use,
    // Cleartext, ApplyBearer, or ApplyBasic of a keel/secret carrier.
    secretcheck.NoCleartextAccess(t, "example.com/app/auth.SignRequest")
}

func TestRedactionCanary(t *testing.T) {
    canaries := []string{"example-canary-token"}
    if err := redacttest.WriteVariants(redactingWriter, canaries); err != nil {
        t.Fatal(err)
    }
    hits, err := redacttest.Sweep([]string{logPath}, canaries)
    if err != nil {
        t.Fatal(err)
    }
    if len(hits) != 0 {
        t.Fatal("leaked canaries:", hits)
    }
}
```

### Process execution

```go
import procexec "github.com/david-aggeler/keel/exec"

output := procexec.NewCapture(1024 * 1024) // caller owns the retained bytes
proc, err := procexec.Start(context.Background(), procexec.Request{
    Stdout:  output,
    Program: "echo",
    Args:    []string{"hello from keel/exec"},
    Logger:  logger, // START/END lifecycle records land here
})
if err != nil {
    // handle
}
_, err = proc.Wait() // Start returns immediately; Wait blocks
if err != nil {
    // handle
}
fmt.Print(output.String())
```

### CLI

```go
import "github.com/david-aggeler/keel/cli"

root := &cli.CommandSpec{
    Name: "keel-demo",
    Config: cli.Config{
        Program: "keel-demo",
        Usage:   "keel-demo <command> [args]",
        GlobalFlags: []cli.FlagSpec{
            {Name: "mode", Value: "human|ai|json", Default: "human", Short: "Console protocol."},
        },
    },
    Subcommands: []*cli.CommandSpec{{
        Name:  "echo",
        Use:   "echo <text>",
        Short: "Print text.",
        Handler: func(_ context.Context, args []string) error {
            fmt.Println(strings.Join(args, " "))
            return nil
        },
    }},
}

// Start parses the shared global flags and serves every help output and
// usage error itself; the consumer only returns the exit code it reports.
cfg, words, code, done := root.Start(os.Args[1:])
if done {
    os.Exit(code)
}
_ = cfg
err := root.Dispatch(context.Background(), words) // walks the tree, runs the handler
```

### Worktrees

```go
import (
    "context"

    logging "github.com/david-aggeler/keel/log"
    "github.com/david-aggeler/keel/worktree"
)

mgr, err := worktree.New(worktree.Config{
    RepoRoot: repoRoot,
    Base:     "main",
    Logger:   logging.Discard(),
})
if err != nil {
    // handle
}
wt, err := mgr.Up(context.Background(), "spike-1")
if err != nil {
    // handle
}
res, err := mgr.Down(context.Background(), "spike-1", worktree.DownOptions{}) // takes the work-item name
_, _ = wt, res
```

### Test Bridge

```go
import (
    "context"

    "github.com/david-aggeler/keel/testbridge"
)

// Mount the canonical test-bridge command tree onto a devtool CLI.
tree := testbridge.NewCommandSpec(myBridge)
err := tree.Dispatch(context.Background(), args)
```

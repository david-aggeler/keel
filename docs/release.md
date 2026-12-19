# Cutting a keel release and bumping consumers

keel ships as **one** public Apache-2.0 Go module,
`github.com/david-aggeler/keel`, plus the Keel Test Bridge VSIX from `vsix/`,
with one tag/version per release. Anonymous `go get` must always work — never
add GOPRIVATE, tokens, netrc, or Docker build secrets on any path.

The whole loop is driven by keel's own CLI, `keel-dev` — keel dogfooding
keel/log and keel/exec. Record operations (issues, CRs, requirements) are **not**
part of this loop; use `openbrain-client` from PATH for those. The root
`VERSION` file is the release-of-record and must be bumped before releasing.

## Upcoming release notes: exec output API break

Child output now goes only to the caller's writer. Update consumers before
bumping keel; the removed fields have no compatibility aliases.

| Changed API | Replacement |
| --- | --- |
| `Result.Stdout` removed | Pass `exec.NewCapture(limit)` as `Request.Stdout`; read its `String()` after `Wait`. |
| `Result.Stderr` removed | Pass a separate capture as `Request.Stderr`; read it after `Wait`. |
| `Request.CaptureWithTee` removed | Pass the writer that owns the output. For multiple destinations, compose caller-held writers with `io.MultiWriter`. |
| `Request.UnboundedTee` removed | Leave `MaxOutputBytes` non-positive for unlimited streaming. |
| Nil `Request.Stdout` / `Stderr` | Discards that stream. With no logger or positive volume limit, uses the null device without a pipe or copy goroutine. |
| `Request.MaxOutputBytes` | Opt-in combined volume limit: positive N admits N bytes, byte N+1 cancels and fails the run; non-positive counts nothing. |
| Lifecycle attributes | `unbounded_tee` is gone; a positive limit appears as `max_output_bytes` on START and END. |

`Result` now contains only `ExitCode` and `Duration`. `DefaultMaxOutputBytes`
remains the default budget for caller-held captures and the CLI adapters;
the core runner applies no default limit. Logger line records and failure-tail
replay continue regardless of the writer. Callers own writer memory and
liveness: writer errors end the run, while a writer that never returns blocks
`Wait`.

## 1. Cut the release

From a clean checkout of `main`:

```sh
printf 'X.Y.Z\n' > VERSION
git add VERSION
git commit -m "chore: bump VERSION to X.Y.Z"
just publish vX.Y.Z
```

The `release` verb runs, in order, and **aborts before creating any tag** if a
preflight step fails:

1. **Version check** — `vX.Y.Z` must be a strict semver tag (`v0.1.0`,
   `v1.2.3-rc.1`).
2. **VERSION match** — root `VERSION` must contain `X.Y.Z` exactly. A mismatch
   aborts before any tag or GitHub release is created.
3. **Clean tree** — `git status --porcelain` must be empty.
4. **Tag absent** — `vX.Y.Z` must not already exist locally.
5. **Stamp + commit the VSIX version** — `vsix/package.json` is stamped from
   the release tag and the stamp is **committed**, so the gates, tag, and
   release asset all use the same version (one version, no dirty-stamp drift).
6. **Green core gate** — the full `keel-dev ci` sequence (gofmt, `go build ./...`,
   `go vet ./...`, the compiled-in lint policies, `go test ./...`) must pass.
7. **Green VSIX gate** — `keel-dev vsix ci` runs pnpm compile/lint and the
   headless VS Code extension suite. It fails loudly if Node, pnpm, or xvfb is
   absent.
Only then does it:

8. **VSIX asset build** — `pnpm --dir vsix run package:vsix` builds the
   release asset from that committed state into `bin/`.
9. Create the annotated tag `vX.Y.Z` and push it — plus the release (stamp)
   commit via `git push origin HEAD` — to `origin`, so `origin/main` carries
   the stamped manifest the tag points at.
10. Create the GitHub release with `gh release create ... --generate-notes`,
   attaching `bin/keel-test-bridge-X.Y.Z.vsix`.
11. **Verify anonymous resolution** — in a throwaway module with a fresh
   `GOMODCACHE` and every private-access escape hatch scrubbed
   (`GOPRIVATE`/`GOINSECURE`/`GONOSUMDB` empty, global git config ignored), run
   `go get github.com/david-aggeler/keel@vX.Y.Z` and fail loudly if it does not
   resolve. Retries a few times to absorb proxy.golang.org propagation lag.

keel runs no GitHub Actions CI — the `release` verb's own clean-cache fetch check
(step 11) is the proof that the tag is publicly fetchable. To re-check a tag later,
run `keel-dev verify vX.Y.Z` (see below).

### Prerequisites

- `git`, `go`, `gh` (authenticated: `gh auth status`), Node, pnpm, and xvfb on
  PATH.
- Push access to `origin` and permission to create GitHub releases.

## 2. Sync gold product_version

<!-- DHF-REQ: keel/requirement-112 -->

After the release succeeds, advance gold's `product_version` for product `keel`
through the gold MCP admin product-plane tools (a release is driven from a
session that has the gold MCP; no export/import round-trip, no hand-edited
JSON bundle):

A product_version name is permanent once created. Never change a row's
version name: records stamp the name at write time and keep it, so a renamed
row orphans every record written against it (keel/issue-271).

1. `admin_list_product_versions(product: "keel")` — find the one
   `in_development` row and compare it with the release version `X.Y.Z`:
   - **Case A** — the open row is `X.Y.Z`. Use it.
   - **Case B** — the open row is a different version (for example the open
     row is `0.12.1` and the release is `0.13.0`). First set the unused open
     row to `deprecated` with `admin_advance_product_version_status`. Then
     create the `X.Y.Z` row with `admin_create_product_version` and use it.
     Keep this order: gold allows only one `in_development` row, so the create
     fails with `in_development_exists` while the open row is still in
     development (keel/issue-273).
2. `admin_update_product_version` — write the release evidence onto the
   `X.Y.Z` row: tag `vX.Y.Z`, stamp commit, VSIX asset name, the anonymous
   `go get` result, and the `release_notes` ref when one exists (fields `Body`
   and `ReleaseNotes`). Do not change the row's version name.
3. `admin_advance_product_version_status` — advance the `X.Y.Z` row to
   `released`.
4. Open the next development line: create the `X.Y.(Z+1)` row with
   `admin_create_product_version`. It is the one `in_development` row. If the
   next release turns out to be a minor or major, that release takes case B.
5. Re-run `admin_list_product_versions(product: "keel")` and confirm the
   `X.Y.Z` row reads `released`, any unused row reads `deprecated`, and
   exactly one row is `in_development`.

The surface writes `Status`, `Body`, `ReleaseNotes`, `GitTag`, and
`ReleaseDate`; row IDs and timestamps are server-owned. Executing the
`openbrain-client` binary from keel tooling is permitted, but the
product_version sync does not use it — and no SoR client code ever enters
`keel-dev` or keel's compile graph.

If the gold MCP is unavailable in the releasing session, stop and hand back to
the owner with that blocker; do not add SoR client code to `keel-dev`.

## 3. Verify an existing tag

To re-check a tag without cutting anything (what `keel-dev verify` proves —
keel runs no CI service; this is an on-demand check):

```sh
go run ./cmd/keel-dev verify vX.Y.Z
```

## 4. Bump a consumer

In each consumer repo that depends on keel:

```sh
go get github.com/david-aggeler/keel@vX.Y.Z
go mod tidy
```

Then confirm the build is green **with no local `replace`/`use` directive** for
keel and **no credentials** in the Docker build — the Docker stage must resolve
keel anonymously (`go get` with no secrets mounted) and build green. If the
consumer carries a transitional local `use`/`replace` pointing at a keel checkout,
migrating it onto the tagged release means removing that directive so the tagged
module resolves from the proxy, then running the consumer's full gate.

### Bridge exit

Once keel's own pipeline is green and at least one consumer builds on a tagged
release, remove any transitional local `use`/`replace` directive that points a
consumer's build at a keel checkout. keel then stands alone on its own CI +
release loop.

## Versioning

Semantic versioning. Pre-1.0, breaking changes bump the minor. The subpackages
(`log`, `exec`, `exec/claude`, `exec/codex`) share the single module version —
there is no per-package tag.

## v0.5 migration notes

### keel/log sink verbosity fields

`log.Config.Level` was removed for v0.5. Use the explicit sink-specific fields:

- `log.Config.ConsoleVerbosity` controls the console sink minimum severity. Nil
  preserves the previous default of `slog.LevelInfo`.
- `log.Config.FileVerbosity` controls both file sinks (`TextDir` and
  `JSONLDir`). Nil preserves the previous forensic default of
  `slog.LevelDebug`.

String configuration should use `log.LevelFromString` and `log.LevelToString`.
The accepted vocabulary is `debug`, `info`, `warn`, and `error`; an empty string
maps to `info`, and unknown non-empty strings return an error.

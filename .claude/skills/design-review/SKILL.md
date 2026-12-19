---
name: design-review
description: "Session 2 of apply-discussion: review a prepared design in a fresh context. Reads only the decision-log formal_review (handover A) and the records it names; checks test data derived from real data (keel run logs, consumer usage, peer sessions) through the real producer, the contract against the producer and the existing Go API and command surfaces, names by Neon, the architecture and interface chapters and the verification strategy, legacy support by comparing the development version with the released tag and the consumer pins (new since the last tag: breaking changes allowed), a flow walk from every consumer call to the test rows, and where to test above unit level with the testability gaps. Writes the independent design review formal_review (handover B) with each participant's answers and findings linked, fixes each finding in the design input records (requirements, acs, chapters) with an independent fix check, so apply only cuts change_requests; outcome and clearance for apply. Council first, owner inline. Commands: help, review. Use when the user says: '/design-review', 'design review', 'review the API design', 'is this API ready', 'check the test data and API', 'design-review formal_review-xyz'"
---

# design-review

Project-local pilot for keel, adapted from the openbrain project-local skill of the same name. Session 2 of the apply-discussion flow:

```text
apply-discussion prepare  →  A  →  design-review review <A>  →  B  →  apply-discussion apply
```

The handover contract (fields and sections of A and B) is defined in the apply-discussion skill, sections "Handover A" and "Handover B". This skill implements B for keel. Every record ref below is product `keel` unless it says otherwise.

**Goal:** consistent design inputs. At the end of the review, the requirements, acs, interface and architecture chapters and the test data plan agree with each other, with the code on `main` and with the accepted prototype. `apply` then only cuts change_requests from them. The review therefore fixes what it finds; it does not hand fixes back to `prepare`.

**keel boundary.** keel is a generic foundation. No consumer name (openbrain setting, path, product, scope or tool name) enters a keel record's normative text, keel code or keel tests. A design input that needs one is a finding: the name moves to the consumer's records and keel takes it as an injected parameter.

## Commands

| Command | Writes | Result |
|---|---|---|
| `help [<A>]` | nothing | the checks; with `<A>`: B's state per check, open findings, next command |
| `review <A>` | B, findings as action_items, fixes in the design input records | one review round; outcome and clearance |

`<A>` is the decision-log formal_review. One command per run.

## Entry

- Read A. Refuse when A is missing, its `status` is not `completed`, its Review scope is `none`, or its Open section has a question that touches the scope. Chat: the reason and `/apply-discussion prepare <discussion>`.
- Input is A, the records A names, and committed code and test data on `main`. Never read the chat, session logs, handoff files or executor memory of the session that wrote A.
- A fact the review needs that is not in those records is a **filing gap**: a finding. The review fills it when committed code, data, a schema or the prototype decides it; otherwise it is an owner question. Never fill it from the chat, logs or memory of the session that wrote A.
- Start in a fresh session. When started from a session that wrote A, stop and ask the owner to run it in a fresh one.
- A discussion owned by another product (for example an openbrain exploration whose keel part A covers) is read by its ref. B and every fix stay in product `keel`; the other product's records are never edited from here. Gold rejects cross-product refs in `related`: name them in prose.

## B — the record

Create B on the first round; later rounds update it in place (`if_match`). Load `markup-rules` before writing.

| field | value |
|---|---|
| `type` | `design_input` |
| `title` | `Independent design review on <discussion title>` |
| `details_format` | `html` |
| `subject_refs` | the design input refs from A's Review scope |
| `materials` | A, the prototype, the requirement or ac that plans the test data when there is no fixture yet |
| `related` | A, the discussion (same product only; see Entry) |
| `participants` | chair (this executor), Fable, GPT-6.2 Astra, Gemini Neon (panel), Neon (naming reviewer) |
| `outcome` | `approved` / `approved_with_actions` / `follow_up_required` |
| `action_items` | one per finding: description with refs, `severity` (critical, major, minor), `owner` (review, owner or prepare), `status`; a fixed finding is closed with the edit as evidence (see Fix) |
| `status` | `completed` at the end of each round |
| attachments | each panel member's full answer per round (`<member>-round<n>.md`), uploaded with `openbrain-client --target gold attachment` |

Never edit A. Add B's ref to A's `related` only. A correction to A's "For apply" text (a gate rung, a split, a dependency) goes into B's Clearance as an apply correction; `apply` takes B over A.

Body sections, in this order: Participants, Checks, Flow walk, Test levels, Fixes, Verdict, Clearance.

Every finding in Checks, Flow walk and Test levels gets an HTML anchor (`id="f-<n>"`), names who raised it, and has a matching action_item.

## Checks

### 1. Test data

General rule, every area:

- Synthetic data derived from real data: shapes, sizes, line lengths, encodings and edge cases come from a real source; then the cases the acs name are planted.
- Produced through the real producer of that data (keel/log handler, keel/exec line writer, a real child program, the test-bridge verbs), or checked against its stored shape. Hand-shaped data that only matches the contract fails the check.
- Generated or refreshed by one named command (a `keel-dev` verb or `just` recipe); provenance and the command are written next to the data (`Source:` and `Regeneration command:` lines in the directory's `AGENTS.md` or `README.md`). Large generated data stays gitignored with a committed digest.
- Tests stay hermetic: stub binaries for the claude and codex adapters; the gate never needs a real codex, claude, network or consumer checkout. Live smokes are env-gated (`CODEXCLI_LIVE_SMOKE=1`, `CLAUDECLI_LIVE_SMOKE=1`) and never prove an ac alone.
- Real data that contains owner prompts, credentials or other private content is sanitized before it is committed. keel is a public module: committed test data is published.
- No data yet: an ac (under the requirement that owns the test kit or the feature) names the source, the producer and the planted cases. Then the best clearance is `test data only`.

Real-data sources, in order of preference:

| source | how to reach it |
|---|---|
| keel's own run output | `<root>/.logs/` daily human `.log` and `.jsonl` (all three keel/log sinks), `keel-dev ci` stage output |
| consumer usage | the consumer's call sites and logs; openbrain's checkout at `.devtools/reference/openbrain` (fetch `origin/main` first; check the keel pin with `go version -m` or its `go.mod`) |
| local files on this box | session files (`~/.claude/projects/`, `~/.codex/sessions/`) for agent-CLI child output; existing fixtures under `testdata/` and the in-repo test-bridge fixture set |
| peer sessions | ask `coal-standup`, `iron-standup` or `zinc-standup` for files on their box (run logs, child output); they copy into their scratchpad and say where |
| committed fixtures | as a shape reference only, never as proof that real output looks the same |

#### keel/log and keel/exec

- Records and child lines come from a real run through the keel/log fan-out handler or a keel/exec request on a real child program (or a stub binary that replays captured real output). Check every slog kind the design touches (string, group, error, `fmt.Stringer`, struct, `[]byte`).
- Volumes, line lengths and write splits taken from real gate runs (a gate stage can emit tens of MB); a benchmark corpus matches real output in order of magnitude.

#### Test bridge and VSIX

- Fixtures are the in-repo fixture set only (no peer fixture-sync path). Protocol JSON and JSONL come from the real `keel-dev test-bridge` verbs. Owning chapters: interface_spec-3, interface_spec-7, architecture_description-5 to -7.

#### Other areas

- Name the real source, the producer and the owning chapter in A. An area without a real source is a finding until one is named.

### 2. Contract

- Every exported Go symbol, CLI verb, flag, exit code, config key and file format the design adds or changes is checked against the producing code and against interface_spec-2 (Go module API surface), interface_spec-4 (workspace and runtime contracts) and interface_spec-5 (CLI and VSIX command surface). Command surfaces are read from generated help (`go run ./cmd/keel-dev --help-json`), never from prose.
- The accepted prototype, when there is one, is the specification. Rules are formulas in the acs; the oracle runs the prototype code.
- Every exported type, method, field, parameter and counter has a definition and an ac. One without both is a finding.
- Dependency contract: no external dependency in the keel/log and keel/exec core compile graph. A design that needs one puts it in a separate module or sibling package (as log/otel). Anonymous `go get` must keep working: no GOPRIVATE, tokens or netrc on any build path.
- No normative text traces to a row in A's Rejected list or to an `open` row.

### 3. Consistency and naming

- Same conventions as the existing module: error prefixes are the package path (`keel/exec:`, `keel/exec/codex:`, never bare `exec:`); import aliases `logging` for keel/log and `procexec` for keel/exec; all run output through keel/log; every subprocess through keel/exec; child output only through `lineLogWriter`, never raw `os.Stdout` or `os.Stderr`; the caller owns its writers (keel design_decision-17).
- Neon names every package, exported symbol, verb, flag and field. B records each name and Neon's reason.

### 4. Documents

- Architecture: architecture_description-1 (root) and the owning chapter: keel/log architecture_description-2, keel/exec architecture_description-3, keel/cli architecture_description-4, test bridge architecture_description-5, -6, -7, verification and release architecture_description-8, keel/worktree architecture_description-9.
- Interface: interface_spec-1 (root) and the owning chapter: Go module API interface_spec-2, test-bridge protocol interface_spec-3, workspace and runtime interface_spec-4, CLI and VSIX interface_spec-5, consumed claude and codex CLIs interface_spec-6, consumed VS Code testing API interface_spec-7.
- Verification strategy: keel has no test_strategy records; architecture_description-8 is the strategy. The new tests and their lane are named there. If a test_strategy record exists by the time of the review, it takes precedence: query `list_test_strategy` for product `keel` first.
- A stale chapter is a finding with the edit it needs.

### 5. Legacy support

Compare the version in development with what consumers can run. keel is a library: production is the released tag and the versions consumers pin.

| version | how to read it |
|---|---|
| development | repo-root `VERSION` on `main` (for example `0.19.0`) plus everything merged since the last tag |
| released | the latest release tag: `git tag --sort=-v:refname \| head -1` (for example `v0.19.0`) |
| consumer pins | each known consumer's `go.mod` requirement on `github.com/david-aggeler/keel` (openbrain: `.devtools/reference/openbrain` at `origin/main`); a `go.work` bridge means the consumer builds keel `main` |

For each surface the design touches (exported symbol, field, method, CLI verb or flag, exit code, config key, file format, log record field, protocol message), check if it exists at the released tag: `git grep -n '<name>' v<tag> -- <paths>` or `git show v<tag>:<path>`.

- **New since the last tag** (absent at the released tag): no legacy support. Prefer a clean, minimal and consistent design over compatibility with untagged builds. Breaking changes are allowed: rename, remove or reshape. A compatibility shim, alias, deprecated symbol or dual path for an untagged shape is a finding.
- **Released**: a breaking change to an exported symbol or command surface needs a path named in A (additive change, or a deprecation with its removal version, plus the consumer change_requests that adopt it). keel is pre-1.0, so semver allows the break, but every pinned consumer must still build after its bump: a break without the consumer path is a finding, severity major. Whether to break a released surface is the owner's decision.

B records the development version, the released tag, each consumer pin, and per touched surface: new since the last tag or released.

## Flow walk

For each consumer flow (a downstream Go caller's call path, a `keel-dev` verb, a test-bridge verb, a VSIX command):

| step | caller | keel API or verb | test rows that answer it | ac |
|---|---|---|---|---|

An empty cell is a finding.

## Test levels

Where and when to test the design best, above unit level. Unit tests are the job of the implementing change_request (run-queue dev and review); skip them here. For each level the design needs, say what must be proven there and why a lower level cannot prove it. The `transition_gate` rungs are `prose` ⊂ `static` ⊂ `unit` ⊂ `integration` ⊂ `system`; their commands come from `openbrain-client.yaml` at the repo root, never from a record.

| level | what must be proven | why this level | test data | lane | chapter |
|---|---|---|---|---|---|

Typical reasons per level:

- **integration**: behavior across a real process boundary a fake hides: a real child program (or a stub binary) writing split, oversized or binary output; signal and `WaitDelay` escalation; file sinks under `.logs/`; git worktree effects (architecture_description-9).
- **gate** (`keel-dev ci`): gofmt, vet, in-process lint policies and the total-coverage floor; analyzers a design adds run here.
- **VSIX** (`keel-dev vsix ci`): the headless VS Code suite against the in-repo fixtures.
- **benchmark**: throughput and allocation budgets on a real-sized corpus; say which budget the design needs and on which box it is measured.
- **consumer**: the consumer's own gate builds and passes against keel `main` through the `go.work` bridge or a bumped pin. A keel record never requires a consumer test; it names the consumer obligation in prose for the consumer's records.
- **live check**: an env-gated smoke against a real codex or claude, never in the gate.

### Testability gaps

List every gap in the test data or the API that prevents a test at some level or makes it harder, for example: test data not available to the lane that needs it (gitignored, not regenerated there); no injectable clock, ruleset or environment (a process-global); no seed or digest; a result that hides the counters an assertion needs; no truncation signal; a stub that cannot replay real output; a flow step with no test row. Each gap is a finding with severity and the chapter whose verification section it extends.

The highest level the design needs sets the `transition_gate` `apply` gives the change_request.

## Participants

| participant | role | model | answer | findings | score per round |
|---|---|---|---|---|---|

- Chair: this executor. Panel: Fable, GPT-6.2 Astra, Gemini Neon (`council` skill). Naming reviewer: Neon.
- Each member's full answer per round is attached to B and linked in the answer column; the findings column links the anchors of the findings that member raised (`#f-<n>`).
- Run the panel on the checks, the flow walk and the test levels with A, the records and the test data in hand.
- A question the panel settles from records, code, data or the prototype is a panel finding, and the chair fixes it (see Fix).
- What the panel cannot settle goes to the owner inline in chat, numbered, options and recommendation, link to B. Never a question dialog. Never a choice between versions of a defect. When the owner answers in this session, the chair fixes it the same way.

## Issues: sparingly

An issue records a defect: shipped code that violates an existing requirement or ac. Nothing else is an issue in a design review.

- Before filing one, name the existing requirement or ac it violates and the evidence on `main`. Without both, it is not an issue.
- New work from the design (a test data plan, a deprecation, a migration, a missing rule) is a requirement or an ac, never an issue.
- A finding in the design inputs is an action_item on B and a fix in the records, never an issue.
- An issue filed earlier for new work is a finding: move its content into the requirement or ac that owns it, and retire the issue.

## Fix

After the panel, the chair edits the design input records so that every finding is closed. A finding is not done when it is written down; it is done when the records agree.

**Write set:** the requirements, acs, interface_spec and architecture_description chapters and design_decisions in product `keel` that A names or that a finding touches; new acs and requirements where a rule, bound or field has none, the test data plan included. Never A, the discussion, a change_request, or a record of another product. A record edit is SoR work and needs no change_request.

| fix kind | example | who decides |
|---|---|---|
| mechanical | wrong name, stale text, wrong ref, a value the code or schema fixes | the evidence; the chair edits |
| panel-settled | a bound, a rule or a frame the records, code, data or prototype decide | the panel; the chair edits |
| naming | package, symbol, verb, flag, field, test task | Neon; the chair edits |
| owner choice | scope, a product rule, breaking a released surface | the owner inline; the chair edits after the answer |
| scope change | a new item, a withdrawn requirement, a new discussion question | `prepare`; the item stays open, owner `prepare` |

Rules:

- Write current state: rewrite the text, no amendment or journal sections. The trail lives in B.
- Load `markup-rules` before an html edit; use `if_match`.
- Close each fixed action_item with the record, the changed text (before and after, short) and the evidence. B's Fixes section lists the same, one row per finding with an anchor link.
- **Fix check:** before the verdict, one panel member who did not raise the finding re-reads the edited records against it. A fix it rejects reopens the item. This keeps the review independent of its own edits.

## Rounds

- Round 1 runs every check on all of A and the records it names.
- Later rounds (after `prepare` changed scope, or after an owner answer that came between sessions) check the items still open, the fix checks, and the text changed since the last round. A new finding is allowed in unchanged text only when it makes an ac unprovable or would ship a wrong behavior.

## Verdict and clearance

| outcome | when | clearance |
|---|---|---|
| `approved` | all checks pass, every action item closed | `full` |
| `approved_with_actions` | only minor items open | `full` |
| `follow_up_required` | a critical or major item waits on an owner answer or a `prepare` scope change | `none` |
| `follow_up_required` | only the fixture is missing; the rest passes | `test data only` |

Chat: one line per check (pass, fixed count, open count), the fixes made (record links), the outcome, the clearance, B's link, then `safe to clear` and the next command: `/apply-discussion apply <discussion>` for `full` or `test data only`; for `none`, `/design-review review <A>` when only owner answers are pending (give the questions inline first), `/apply-discussion prepare <discussion>` when an item is owner `prepare`.

## help

Read-only. Print the Commands table, the five checks, the flow walk, the test levels and the fix kinds. With `<A>`: find B through A's `related`, list each check as pass, finding or not run, the open action items, and one next command.

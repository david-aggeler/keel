---
name: council
description: Trigger this if the user says 'council'.
---

# Council

Give council the updated implementation. It shall also use the latest design input.

Bring in three delegates to help with the user's request, usually for review
or feedback. Use one strong model from each of three different providers, at
high reasoning effort. If the user's instructions name council members, use
those. Otherwise pick the latest flagship model from each provider, for
example Claude Fable, GPT Astra, and Gemini Neon.

Use the harness's subagent tools. If you cannot reach three providers, or a named
member is unavailable, report it instead of substituting.

Give each delegate the request and relevant context. For review or feedback,
keep their work read-only. Collect their responses and summarize the useful
findings, disagreements, and recommended next steps.

Do not wait idle. When a result arrives, check its findings against the code
at once and decide what to fix while the other delegates run. Do not edit
files while a delegate still reviews the same checkout. If the user's
instructions mark a delegate as non-blocking, do not wait for it; treat a
late result as feedback and do not record its score.

For a code review, ask each delegate for a score out of 10.
Count each full review pass as one round.
A fresh review after fixes starts a new round.

If the work ends in a pull request, put the results in the PR description.
Put this section before the model and harness line at the end:

```markdown
## Council review

Rounds: 2

| Delegate | Round 1 | Round 2 |
| --- | --- | --- |
| Claude Fable | 7/10 | 9/10 |
| GPT Astra | 8/10 | 10/10 |
| Gemini Neon | 7/10 | 9/10 |
```

If a delegate gives no score, write `no score`. Do not invent one.
If the PR is open, edit the description. Do not post a comment for this.
If there is no PR, put the same results in the final reply only.

If you agree with their recommendations, make the changes and request a fresh
review after. Continue this process until all delegates are satisfied with the
outcome.

Do not let repeated reviews result in scope creep. It is your job to fight to
keep scope limited.

## keel

This section is the only local addition. It names the members, the harness
tools, and where the results go. Adapted from the openbrain project-local
council skill.

Council members (the owner names these):

| Delegate | Harness tool |
| --- | --- |
| Fable | `Agent` tool, `model: fable`, `subagent_type: general-purpose`, `effort: high` |
| GPT-6.2 Astra | `codex exec -m gpt-6.2-astra -c model_reasoning_effort=high -s read-only -C /projects/keel --skip-git-repo-check -o <answer.md> "<brief>" < /dev/null` |
| Gemini Neon | `agy -p "<brief>" --model gemini-4-neon-high --dangerously-skip-permissions --disable-slash-commands --output-format text --print-timeout 580s > <answer.md>`, run from `/projects/keel` |

- Run Astra and Neon with `Bash` `run_in_background`, Fable as a background
  `Agent`. Capture the exit code as `rc`. A nonzero `rc` or an empty answer
  means the member is unavailable for that round.
- Close Astra's stdin with `< /dev/null`. With the prompt as an argument,
  `codex exec` still reads stdin ("Reading additional input from stdin...")
  and a background run without a closed stdin can wait forever.
- Neon's model takes the slug (`gemini-4-neon-high`) or the display name
  (`"Gemini Neon (High)"`). A wrong name exits 1 and prints the model list to
  stderr: `agy models` lists the valid ones.
- To stop a hung member, kill it by PID (`pgrep -f` first), never with
  `pkill -f` on the command text: the pattern also matches the shell of a
  rerun that carries the same command line, and kills it.
- Neon runs headless and cannot answer a permission prompt.
  `--dangerously-skip-permissions` approves its tool calls. The `deny` list
  in `~/.gemini/antigravity-cli/settings.json` still applies and blocks git
  writes and destructive commands. Neon reaches gold only through an `agy mcp
  add gold ...` entry on the box. If `agy mcp list` shows no `gold`, Neon
  cannot read the records, so treat it as unavailable and say why.
- Put the brief and the answers in
  `/projects/keel/scratchpad/council/<subject>/`.
- Context comes from gold records, product `keel`. Give record refs and
  links, not copies. A cross-product input (for example an openbrain
  exploration that drives keel work) is named by its ref in the brief; the
  members read it from gold the same way. All three members reach gold
  through their own MCP config. Read-only means: only `get_*`, `list_*`,
  `search_*` gold calls, no file edits, no git writes.
- keel has no pull requests. The reviewed record (change_request,
  design_decision, ...) takes the place of the PR. Record the results in one
  `formal_review` in gold, product `keel`, that names it in `subject_refs`,
  with the `## Council review` section in `details`. Update that record for
  each round instead of making a new one, and link it in the final reply.

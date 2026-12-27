# Recorded adapter fixtures

Each directory <cli>/<case>/ holds one planted case of keel/requirement-238:
stdout.jsonl, stderr.txt and exit.txt for a run, rpc.jsonl for an app-server or
control-protocol exchange, commands.jsonl for a command sequence, and
manifest.json. A derived case names its source recording and the edited fields
in its manifest. Do not edit these files by hand.

Source: real runs of the installed claude, codex and agy CLIs on the operator box, through the recorder
Regeneration command: go run ./cmd/keel-dev testdata agent-record --reviewed-by <identity> <cli> <case>
Reviewed-by: agent:claude (CR-391 dev)

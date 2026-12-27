package agentrecord

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// derivation edits the files of a source recording into a derived case and
// names each edited field.
type derivation struct {
	edited []string
	apply  func(files map[string][]byte) (map[string][]byte, error)
}

// agy400Short is the recorded AGY_ERROR short_error of the upstream HTTP 400
// (keel/exploration-4, scratchpad/agy-probe/400).
const agy400Short = "INVALID_ARGUMENT (code 400): * GenerateContentRequest.tools[0].function_declarations[169].parameters.properties[tags].items: missing field."

// agy400Stderr is the recorded stderr of that run, error_id sanitized.
var agy400Stderr = `AGY_ERROR: {"short_error":"` + agy400Short + `","status":"INVALID_ARGUMENT","error_code":400,"code_kind":"http","retryable":false,"error_id":"<id>"}` + "\n" +
	"error: " + agy400Short + "\n"

// agy400Exit is the recorded exit code of that run.
const agy400Exit = "3\n"

var percentCell = regexp.MustCompile(`\t\d+%\t`)

// derivations is keyed by cli/case.
var derivations = map[string]derivation{
	"claude/quota_exhausted": {
		edited: []string{
			"stdout.jsonl rate_limit_event.rate_limit_info.status = rejected",
			"stdout.jsonl rate_limit_event.rate_limit_info.unifiedWindows.*.status = rejected",
			"stdout.jsonl rate_limit_event.rate_limit_info every utilization = 1",
			"stdout.jsonl rate_limit_event.rate_limit_info every at_limit = true",
		},
		apply: func(files map[string][]byte) (map[string][]byte, error) {
			out, n, err := rewriteLines(files["stdout.jsonl"], func(top map[string]any) bool { return top["type"] == "rate_limit_event" },
				func(path, key string, v any) (string, bool) {
					switch {
					case path == "rate_limit_info.status", strings.HasPrefix(path, "rate_limit_info.unifiedWindows.") && key == "status":
						return `"rejected"`, true
					case strings.HasPrefix(path, "rate_limit_info.") && key == "utilization":
						return "1", true
					case strings.HasPrefix(path, "rate_limit_info.") && key == "at_limit":
						return "true", true
					}
					return "", false
				})
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, errors.New("the source recording holds no rate_limit_event limit field")
			}
			files["stdout.jsonl"] = out
			return files, nil
		},
	},
	"codex/quota_exhausted": {
		edited: []string{"rpc.jsonl account/rateLimits/read result: every usedPercent = 100"},
		apply: func(files map[string][]byte) (map[string][]byte, error) {
			out, n, err := rewriteLines(files["rpc.jsonl"], func(top map[string]any) bool {
				res, _ := top["result"].(map[string]any)
				return res != nil && res["rateLimits"] != nil
			}, func(_, key string, _ any) (string, bool) {
				if key == "usedPercent" {
					return "100", true
				}
				return "", false
			})
			if err != nil {
				return nil, err
			}
			if n == 0 {
				return nil, errors.New("the source recording holds no usedPercent field")
			}
			files["rpc.jsonl"] = out
			return files, nil
		},
	},
	"agy/quota_exhausted": {
		edited: []string{
			"commands.jsonl usage --json stdout: every remaining_fraction = 0",
			"commands.jsonl usage --json stdout: response percent cells = 0%",
		},
		apply: func(files map[string][]byte) (map[string][]byte, error) {
			var lines []commandLine
			dec := json.NewDecoder(bytes.NewReader(files["commands.jsonl"]))
			edits := 0
			for {
				var l commandLine
				if err := dec.Decode(&l); errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					return nil, err
				}
				if strings.Join(l.Argv, " ") == "agy usage --json" {
					out, n, err := rewriteLines([]byte(l.Stdout), func(map[string]any) bool { return true }, func(path, key string, v any) (string, bool) {
						switch {
						case key == "remaining_fraction":
							return "0", true
						case path == "response":
							s, _ := v.(string)
							return quote(percentCell.ReplaceAllString(s, "\t0%\t")), true
						}
						return "", false
					})
					if err != nil {
						return nil, err
					}
					l.Stdout = string(out)
					edits += n
				}
				lines = append(lines, l)
			}
			if edits == 0 {
				return nil, errors.New("the source recording holds no remaining_fraction field")
			}
			files["commands.jsonl"] = encodeCommands(lines)
			return files, nil
		},
	},
	"agy/upstream_http_400": {
		edited: []string{
			"stdout.jsonl step_update events removed",
			"stdout.jsonl result = the recorded ERROR result of the upstream HTTP 400 (status, response, error, duration_seconds, num_turns, usage, finished_reason)",
			"stderr.txt = the recorded AGY_ERROR invalid-argument 400 line and its error line",
			"exit.txt = 3, the recorded exit code",
		},
		apply: func(files map[string][]byte) (map[string][]byte, error) {
			var out bytes.Buffer
			results := 0
			for _, line := range bytes.Split(bytes.TrimRight(files["stdout.jsonl"], "\n"), []byte("\n")) {
				var top struct {
					Event  string `json:"event"`
					Result struct {
						ConversationID string `json:"conversation_id"`
					} `json:"result"`
				}
				if err := json.Unmarshal(line, &top); err != nil {
					return nil, fmt.Errorf("source stdout line is not JSON: %w", err)
				}
				switch top.Event {
				case "step_update":
					continue
				case "result":
					results++
					out.WriteString(`{"event":"result","result":{"conversation_id":` + quote(top.Result.ConversationID) +
						`,"status":"ERROR","response":"","error":` + quote(agy400Short) +
						`,"duration_seconds":0,"num_turns":1,"usage":{"input_tokens":0,"output_tokens":0,"thinking_tokens":0,"cache_read_tokens":0,"total_tokens":0},"finished_reason":"error"}}` + "\n")
				default:
					out.Write(line)
					out.WriteByte('\n')
				}
			}
			if results != 1 {
				return nil, fmt.Errorf("the source recording holds %d result events, want 1", results)
			}
			files["stdout.jsonl"] = out.Bytes()
			files["stderr.txt"] = []byte(agy400Stderr)
			files["exit.txt"] = []byte(agy400Exit)
			return files, nil
		},
	},
}

func quote(s string) string {
	var b bytes.Buffer
	writeString(&b, s)
	return b.String()
}

// derive writes a derived case from the committed files of its source case.
//
// DHF-REQ: keel/requirement-238
func (r *Recorder) derive(c Case) error {
	key := c.CLI + "/" + c.Name
	d, ok := derivations[key]
	if !ok {
		return fmt.Errorf("keel/agentrecord: %s has no derivation", key)
	}
	srcDir := filepath.Join(r.Root, filepath.FromSlash(RecordedDir), c.CLI, c.DerivedFrom)
	var src Manifest
	data, err := os.ReadFile(filepath.Join(srcDir, "manifest.json"))
	if err != nil {
		return fmt.Errorf("keel/agentrecord: %s: record %s/%s first: %w", key, c.CLI, c.DerivedFrom, err)
	}
	if err := json.Unmarshal(data, &src); err != nil {
		return fmt.Errorf("keel/agentrecord: %s: source manifest: %w", key, err)
	}
	if src.Kind != c.Kind || src.DerivedFrom != "" {
		return fmt.Errorf("keel/agentrecord: %s: source %s/%s is not a %s recording", key, c.CLI, c.DerivedFrom, c.Kind)
	}
	files := map[string][]byte{}
	for _, name := range streamFiles[c.Kind] {
		b, err := os.ReadFile(filepath.Join(srcDir, name))
		if err != nil {
			return fmt.Errorf("keel/agentrecord: %s: source file: %w", key, err)
		}
		files[name] = b
	}
	files, err = d.apply(files)
	if err != nil {
		return fmt.Errorf("keel/agentrecord: %s: %w", key, err)
	}
	m := Manifest{
		CLI: c.CLI, CLIVersion: src.CLIVersion, Case: c.Name, Kind: c.Kind, RecordedAt: src.RecordedAt,
		Argv: src.Argv, EnvProfile: src.EnvProfile,
		Source:              "derived from the " + c.CLI + "/" + c.DerivedFrom + " recording by the recorder; no CLI run",
		RegenerationCommand: RegenerationCommand(c.CLI, c.Name), ReviewedBy: r.ReviewedBy,
		DerivedFrom: c.CLI + "/" + c.DerivedFrom, EditedFields: d.edited,
	}
	return r.write(c, m, files, r.literals(env{}))
}

// rewriteLines rewrites the scalar leaves of each JSON line whose top-level
// object passes match, keeping key order and number text. fn returns the raw
// JSON replacement of a leaf. It returns the number of replaced leaves.
func rewriteLines(data []byte, match func(map[string]any) bool, fn func(path, key string, v any) (string, bool)) ([]byte, int, error) {
	var out bytes.Buffer
	total := 0
	for _, line := range bytes.SplitAfter(data, []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		body := bytes.TrimRight(line, "\n")
		var top map[string]any
		if json.Unmarshal(body, &top) != nil || !match(top) {
			out.Write(line)
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.UseNumber()
		var b bytes.Buffer
		n, err := rewriteValue(dec, &b, "", "", fn)
		if err != nil {
			return nil, 0, err
		}
		total += n
		out.Write(b.Bytes())
		out.Write(line[len(body):])
	}
	return out.Bytes(), total, nil
}

func rewriteValue(dec *json.Decoder, out *bytes.Buffer, path, key string, fn func(path, key string, v any) (string, bool)) (int, error) {
	tok, err := dec.Token()
	if err != nil {
		return 0, err
	}
	n := 0
	switch v := tok.(type) {
	case json.Delim:
		open, closer := byte('{'), byte('}')
		if v == '[' {
			open, closer = '[', ']'
		}
		out.WriteByte(open)
		for first := true; dec.More(); first = false {
			if !first {
				out.WriteByte(',')
			}
			childPath, childKey := path+"[]", key
			if open == '{' {
				kt, err := dec.Token()
				if err != nil {
					return 0, err
				}
				k, _ := kt.(string)
				writeString(out, k)
				out.WriteByte(':')
				childPath, childKey = join(path, k), k
			}
			m, err := rewriteValue(dec, out, childPath, childKey, fn)
			if err != nil {
				return 0, err
			}
			n += m
		}
		if _, err := dec.Token(); err != nil {
			return 0, err
		}
		out.WriteByte(closer)
	default:
		if raw, ok := fn(path, key, v); ok {
			out.WriteString(raw)
			return 1, nil
		}
		switch x := v.(type) {
		case string:
			writeString(out, x)
		case json.Number:
			out.WriteString(x.String())
		case bool:
			out.WriteString(map[bool]string{true: "true", false: "false"}[x])
		case nil:
			out.WriteString("null")
		}
	}
	return n, nil
}

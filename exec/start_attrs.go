package exec

import "fmt"

// DHF-REQ: keel/requirement-239
func validateStartAttrs(attrs []any) error {
	if len(attrs)%2 != 0 {
		return fmt.Errorf("keel/exec: StartAttrs has odd length")
	}
	for i := 0; i < len(attrs); i += 2 {
		key, ok := attrs[i].(string)
		if !ok {
			return fmt.Errorf("keel/exec: StartAttrs key must be a string")
		}
		switch key {
		case "event_type", "process_id", "program", "cmd", "command_line", "working_dir", "max_output_bytes", "started_at", "error", "exit_code", "elapsed_ms", "kill_reason", "output_tail_lines", "stdout_bytes", "stderr_bytes", "cancel_signal", "cancel_force_killed":
			return fmt.Errorf("keel/exec: StartAttrs reserved key %q", key)
		}
	}
	return nil
}

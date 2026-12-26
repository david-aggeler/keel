package exec

import (
	"bytes"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/david-aggeler/keel/secret"
)

type gitCredential struct {
	key, user string
	secret    secret.Value
}

// SetGitCredential supplies one host credential to git. At each start the run
// writes the credential into a new pipe and passes its read end to git as an
// extra file descriptor after the [Request.Configure] ExtraFiles; a credential
// helper set through GIT_CONFIG_* variables reads it once. No variable holds
// the credential. It needs git 2.31 or later, sh, cat and a unix platform.
// DHF-REQ: keel/requirement-211
func (e *Env) SetGitCredential(hostURL, user string, s secret.Value) *Env {
	u, err := url.Parse(hostURL)
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(hostURL, "?#") || (u.Scheme != "http" && u.Scheme != "https") {
		e.data().err = fmt.Errorf("keel/exec: invalid git credential URL")
		return e
	}
	// Git treats '*' in credential URL hosts as a pattern, not a literal host.
	if strings.Contains(u.Hostname(), "*") {
		e.data().err = fmt.Errorf("keel/exec: invalid git credential URL")
		return e
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			e.data().err = fmt.Errorf("keel/exec: invalid git credential URL")
			return e
		}
	}
	if (u.Scheme == "https" && port == "443") || (u.Scheme == "http" && port == "80") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host = net.JoinHostPort(u.Hostname(), port)
		host = strings.ToLower(host)
	}
	key := u.Scheme + "://" + host
	for _, old := range e.data().git {
		if old.key == key {
			e.data().err = fmt.Errorf("keel/exec: git credential for %s is set twice", key)
			return e
		}
	}
	invalid := false
	if s.Use(func(c []byte) error {
		invalid = strings.ContainsAny(user, "\r\n\x00") || bytes.ContainsAny(c, "\r\n\x00") || len(user)+len(c) > maxGitCredential
		return nil
	}) != nil {
		e.data().err = &unsetError{msg: fmt.Sprintf("keel/exec: git credential for %s is not set", key)}
		return e
	}
	if invalid {
		e.data().err = fmt.Errorf("keel/exec: invalid git credential for %s", key)
		return e
	}
	e.data().git = append(e.data().git, gitCredential{key, user, s})
	return e
}

// maxGitCredential bounds user and secret together, so the whole answer fits
// the buffer of a fresh pipe and the write never blocks.
const maxGitCredential = 4096

// maxHelperFD is the last descriptor that POSIX sh (dash) accepts in <&n.
const maxHelperFD = 9

// gitValues writes the configuration that makes git read each host's
// credential from a pipe at descriptor fd+i. No variable holds a credential,
// so it is not in /proc/<pid>/environ of git or of its children (owner
// decision 2026-12-23, openbrain/ac-5127).
//
// DHF-REQ: keel/requirement-211
func (e *Env) gitValues(values map[string]envValue, fd int) error {
	if len(e.state().git) == 0 {
		return nil
	}
	if !gitPipeSupported {
		return fmt.Errorf("keel/exec: SetGitCredential needs a unix platform")
	}
	if fd+len(e.state().git)-1 > maxHelperFD {
		return fmt.Errorf("keel/exec: SetGitCredential needs a free file descriptor up to %d; Configure set too many ExtraFiles", maxHelperFD)
	}
	for n := range values {
		if n == "GIT_CONFIG_COUNT" || strings.HasPrefix(n, "GIT_CONFIG_KEY_") || strings.HasPrefix(n, "GIT_CONFIG_VALUE_") || strings.HasPrefix(n, "KEEL_GIT_") {
			return fmt.Errorf("keel/exec: SetGitCredential conflicts with environment variable %s", n)
		}
	}
	for i, g := range e.state().git {
		for j := 0; j < 2; j++ {
			n := strconv.Itoa(i*2 + j)
			values["GIT_CONFIG_KEY_"+n] = envValue{value: "credential." + g.key + ".helper"}
			helper := ""
			if j == 1 {
				helper = "!f() { test \"$1\" = get || return 0; cat <&" + strconv.Itoa(fd+i) + "; }; f"
			}
			values["GIT_CONFIG_VALUE_"+n] = envValue{value: helper}
		}
	}
	values["GIT_CONFIG_COUNT"] = envValue{value: strconv.Itoa(2 * len(e.state().git))}
	if _, ok := values["GIT_TERMINAL_PROMPT"]; !ok {
		values["GIT_TERMINAL_PROMPT"] = envValue{value: "0"}
	}
	return nil
}

// gitPipes opens one pipe per host, writes its answer and closes the write
// end. The caller passes the read ends to the child, in order, and closes
// them after the start. A pipe is read once: a second get fails closed.
//
// DHF-REQ: keel/requirement-211
func (e *Env) gitPipes() ([]*os.File, error) {
	if e == nil || e.state == nil {
		return nil, nil
	}
	var files []*os.File
	for _, g := range e.state().git {
		r, w, err := os.Pipe()
		if err != nil {
			closeFiles(files)
			return nil, fmt.Errorf("keel/exec: git credential pipe: %w", err)
		}
		err = g.secret.Use(func(c []byte) error {
			answer := make([]byte, 0, len("username=\npassword=\n")+len(g.user)+len(c))
			answer = append(append(append(append(answer, "username="...), g.user...), "\npassword="...), c...)
			answer = append(answer, '\n')
			defer clear(answer)
			_, writeErr := w.Write(answer)
			return writeErr
		})
		if closeErr := w.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = r.Close()
			closeFiles(files)
			return nil, fmt.Errorf("keel/exec: git credential pipe: write failed")
		}
		files = append(files, r)
	}
	return files, nil
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

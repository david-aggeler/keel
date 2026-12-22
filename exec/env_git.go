package exec

import (
	"fmt"
	"github.com/david-aggeler/keel/redact"
	"net"
	"net/url"
	"strconv"
	"strings"
)

type gitCredential struct {
	key, user string
	secret    redact.Secret
}

// SetGitCredential supplies one host credential using environment configuration.
// DHF-REQ: keel/requirement-211
func (e *Env) SetGitCredential(raw, user string, s redact.Secret) *Env {
	u, err := url.Parse(raw)
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "?#") || (u.Scheme != "http" && u.Scheme != "https") {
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
	if !s.IsSet() {
		e.data().err = fmt.Errorf("keel/exec: git credential for %s is not set", key)
		return e
	}
	if strings.ContainsAny(user+s.Expose(), "\r\n\x00") {
		e.data().err = fmt.Errorf("keel/exec: invalid git credential for %s", key)
		return e
	}
	e.data().git = append(e.data().git, gitCredential{key, user, s})
	return e
}
func (e *Env) gitValues(values map[string]envValue) error {
	if len(e.state().git) == 0 {
		return nil
	}
	for n := range values {
		if n == "GIT_CONFIG_COUNT" || strings.HasPrefix(n, "GIT_CONFIG_KEY_") || strings.HasPrefix(n, "GIT_CONFIG_VALUE_") || strings.HasPrefix(n, "KEEL_GIT_") {
			return fmt.Errorf("keel/exec: SetGitCredential conflicts with environment variable %s", n)
		}
	}
	for i, g := range e.state().git {
		prefix := fmt.Sprintf("KEEL_GIT_%d_", i)
		values[prefix+"USERNAME"] = envValue{value: g.user}
		values[prefix+"PASSWORD"] = envValue{value: g.secret.Expose(), secret: true}
		for j := 0; j < 2; j++ {
			n := strconv.Itoa(i*2 + j)
			values["GIT_CONFIG_KEY_"+n] = envValue{value: "credential." + g.key + ".helper"}
			helper := ""
			if j == 1 {
				helper = "!f() { test \"$1\" = get || return 0; printf 'username=%s\\npassword=%s\\n' \"$" + prefix + "USERNAME\" \"$" + prefix + "PASSWORD\"; }; f"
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

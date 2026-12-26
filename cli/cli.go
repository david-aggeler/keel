// Package cli provides keel's shared command tree, generated help, and
// usage-error contract for first-party developer CLIs.
//
// Consumers describe their CLI as a tree of CommandSpec values. Dispatch walks
// that tree from the root to the deepest matching command, validates
// command-declared flags, and invokes only the matched command's Handler with
// the remaining positional arguments. Commands without handlers, unknown
// commands, and unknown flag-shaped arguments return UsageError so callers can
// render diagnostics consistently and exit with exit code 2.
//
// The same tree is also the source for generated help. Config defines the root
// usage shell, global flag rows, mode-topic additions, and trailing guidance;
// command nodes provide their own usage suffixes, summaries, long descriptions,
// flags, and nested subcommands.
//
// keel/cli owns help end to end. CommandSpec.Start is a program's entry point:
// it parses keel's shared position-independent global flags and serves every
// help output itself — --help, help <topic>, --help-all, --help-json,
// --version, and the help text of a usage error — with its own help renderer.
// keel/cli picks the stream (stdout for requested help, stderr for a usage
// error), the wrap width (from keel/term) and the exit code. Help never passes
// through keel/log, and the package exports no writer-, stream-, format- or
// logger-taking help API, so a consumer supplies help content only.
//
// When Start did not serve the invocation it returns RuntimeConfig and the
// command words for Dispatch. RuntimeConfig's Mode selects the console
// protocol and its Verbose and NoHeader fields route shared behavior. Its
// Quiet, Color, NoInput, and Plain fields carry the operator's output policy;
// ConsoleLevel and TermConfig thread that policy into keel/log and keel/term
// so every consumer resolves it the same way.
//
// DHF-REQ: keel/requirement-21, keel/requirement-30, keel/requirement-57, keel/requirement-166, keel/requirement-172
package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"

	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/term"
)

// Mode names the shared console protocol selected by a CLI invocation.
// Human mode is the default terminal-facing stream; AI and JSON modes are
// machine-facing protocols consumed by automation.
type Mode string

const (
	// ModeHuman renders human-readable console output.
	ModeHuman Mode = "human"
	// ModeAI renders sparse AI-readable console records.
	ModeAI Mode = "ai"
	// ModeJSON renders full JSON console records.
	ModeJSON Mode = "json"
)

// RuntimeConfig is the shared global CLI configuration parsed before command
// dispatch. Binaries use it to handle cross-cutting concerns such as output
// protocol, verbosity, and banner suppression before handing the remaining
// words to a CommandSpec tree. It carries no help request: Start serves help
// before a consumer receives a RuntimeConfig.
// DHF-REQ: keel/requirement-166
type RuntimeConfig struct {
	// Mode is the selected console output mode.
	Mode Mode
	// Verbose enables debug-level console detail.
	Verbose bool
	// NoHeader suppresses the consumer's run banner for machine protocol flows.
	NoHeader bool
	// help requests generated help instead of command execution.
	help bool
	// helpAll requests the full generated help tree instead of command execution.
	helpAll bool
	// helpJSON requests the structured JSON command inventory instead of command
	// execution. It is mode- and path-independent: the whole command tree is
	// always emitted regardless of any trailing command path or output mode.
	helpJSON bool
	// version requests version output instead of command execution.
	version bool
	// Quiet raises the console floor to Warn. It is a console floor only:
	// file sinks keep their own verbosity. See [RuntimeConfig.ConsoleLevel].
	Quiet bool
	// Color is the explicit --color policy. The zero value is
	// [term.ColorAuto]. [RuntimeConfig.EffectiveColor] folds Plain into it.
	Color term.ColorPolicy
	// NoInput forbids interactive prompting. keel prompts nowhere today, so
	// the flag is inert by design; consumers thread it through
	// [RuntimeConfig.TermConfig] so a future prompt is built against it.
	NoInput bool
	// Plain is the pipeline umbrella: no color, no animation, and no
	// prompting. It is equivalent to --color=never together with --no-input.
	Plain bool
}

// ConsoleLevel returns the console floor for this invocation given the
// consumer's own default. Quiet yields Warn, Verbose yields Debug, and
// neither leaves base unchanged. It applies to the console sink only: a
// consumer must not pass it to file-sink verbosity, because quiet declutters
// the terminal and never thins the evidence trail.
//
// DHF-REQ: keel/requirement-166
func (c RuntimeConfig) ConsoleLevel(base slog.Level) slog.Level {
	switch {
	case c.Quiet:
		return slog.LevelWarn
	case c.Verbose:
		return slog.LevelDebug
	default:
		return base
	}
}

// EffectiveColor returns the color policy after the --plain umbrella is
// applied: Plain forces [term.ColorNever]; otherwise it is Color.
//
// DHF-REQ: keel/requirement-166
func (c RuntimeConfig) EffectiveColor() term.ColorPolicy {
	if c.Plain {
		return term.ColorNever
	}
	return c.Color
}

// TermConfig returns the keel/term inputs this invocation's policy flags
// select for stream. The caller may add Getenv and Probe before [term.New].
//
// --color=never forbids every escape sequence, and animation is drawn with
// escape sequences, so it forbids animation as well. That is what makes
// --plain exactly equivalent to --color=never together with --no-input.
//
// DHF-REQ: keel/requirement-166
func (c RuntimeConfig) TermConfig(stream term.Stream) term.Config {
	color := c.EffectiveColor()
	return term.Config{
		Stream:      stream,
		Color:       color,
		NoInput:     c.NoInput || c.Plain,
		NoAnimation: color == term.ColorNever,
	}
}

// helpWidth returns the column count generated help should wrap to on the
// stream c describes: the width keel/term reports when the stream is a
// terminal, and zero (no wrapping) otherwise, so piped help keeps its
// unwrapped lines for grep and diff.
//
// DHF-REQ: keel/requirement-166, keel/requirement-172
func helpWidth(c term.Capability) int {
	if !c.Terminal() {
		return 0
	}
	return c.Size().Cols
}

// ParseColorPolicy parses a --color value. It accepts exactly auto, always,
// and never and rejects every other value with UsageError.
//
// DHF-REQ: keel/requirement-166
func ParseColorPolicy(value string) (term.ColorPolicy, error) {
	switch value {
	case "auto":
		return term.ColorAuto, nil
	case "always":
		return term.ColorAlways, nil
	case "never":
		return term.ColorNever, nil
	default:
		return term.ColorAuto, NewUsageError("unknown --color %q: expected auto, always, or never", value)
	}
}

// Config describes the generated root-help shell around a consumer command
// tree. It keeps program-level usage, global flags, mode-topic additions, and
// final guidance in one data structure so root help and command-topic help stay
// in sync with dispatch.
// DHF-REQ: keel/requirement-21, keel/requirement-101, keel/requirement-176
type Config struct {
	// Program is the executable name shown in generated usage. It is required on
	// the root node: ValidateTree rejects a tree whose root leaves it empty, and
	// there is no fallback to a node's own Name. The root's value wins tree-wide
	// — inheritRootConfig copies it over any value a descendant declares — so one
	// tree names one program on every help page and every usage line.
	Program string
	// Version is the optional program version string. When non-empty,
	// standalone help pages print "<Program> v<Version>" as the first line,
	// --help-all uses it in the opening header banner, and --version prints
	// Version. When empty, standalone help omits the version line,
	// --help-all prints only "<Program>" in the header banner, and
	// --version prints "unknown".
	Version string
	// RootSummary is the opening paragraph in root help.
	RootSummary string
	// ErrorUsage is the root usage line, without the leading "usage:" prefix, that
	// Dispatch quotes in its usage errors. Root help does not render it: the
	// root help synopsis is generated from GlobalFlagSpecs and GlobalFlags.
	ErrorUsage string
	// HelpUsage is the root help entry-point usage line.
	HelpUsage string
	// CommandHelpUsage is the per-command help entry-point usage line.
	CommandHelpUsage string
	// GlobalFlags are parsed by Start and rendered in the root help global flag
	// table. Placeholder flags bind through StringTarget and boolean flags bind through
	// BoolTarget.
	GlobalFlags []FlagSpec
	// ModeHelp contains optional output-mode prose appended to the keel-owned
	// help-only mode topic.
	ModeHelp []string
	// Trailing is optional final root-help guidance.
	Trailing string
	// RootHandler, when set, runs when the program is invoked with no command
	// words. It is the root's own action (for example a showcase), kept on
	// Config because a CommandSpec node never mixes a Handler with children.
	// Generated help marks the root invocable and makes the command optional.
	RootHandler Handler

	// helpWidth, when positive, wraps generated help prose to this many
	// columns. keel/cli sets it from the width keel/term reports for the
	// stream the help goes to; zero leaves help unwrapped.
	helpWidth int
	// helpStdout and helpStderr are the help renderer's streams. Nil means the
	// process's os.Stdout and os.Stderr, read at the time help is written;
	// only this package's tests set them.
	helpStdout, helpStderr io.Writer
}

// Handler executes a matched command during Dispatch. It receives the
// positional arguments and any unbound declared flags left after Dispatch
// strips the matched command path, bound command flags, and the first "--"
// separator. When invoked as Config.RootHandler, it receives nil. Start parses
// and strips global flags before Dispatch.
type Handler func(context.Context, []string) error

// CommandSpec is a node in the shared command tree. A root node holds Config
// plus first-level Subcommands, while leaf nodes usually provide a Handler and
// optional Flags. Dispatch, generated usage, and generated help all read this
// same model so CLIs do not maintain separate command registries.
// DHF-REQ: keel/requirement-21, keel/requirement-188
type CommandSpec struct {
	// Name is the command token used for tree navigation.
	Name string
	// UsageSuffix overrides the text appended after Config.Program in the
	// command's generated usage line. When empty, Usage falls back to
	// Config.ErrorUsage on the root or builds the suffix from the command
	// path plus Args or Subcommands on a child node.
	UsageSuffix string
	// Short is the one-line summary shown in command lists.
	Short string
	// Long is optional longer command help prose.
	Long string
	// Args describes positional arguments when UsageSuffix is not supplied.
	Args string
	// HelpCategory is an optional display-only label. Generated help lists the
	// command under a "<HelpCategory>:" heading among its siblings in its
	// parent's help, and --help-json reports it as help_category. It is not
	// inherited by the command's own subcommands, is never part of the typed
	// command path, and has no effect on dispatch or parsing.
	HelpCategory string
	// Flags are command-specific flags rendered in command help.
	Flags []FlagSpec
	// FlagGroups are cross-flag presence rules over Flags, enforced by Dispatch
	// after Required, RequiredWhen and ForbiddenWhen, and rendered in command
	// help and --help-json.
	FlagGroups []FlagGroup
	// ExitCodes are optional process exit-code rows rendered in generated help
	// and structured help JSON for commands with a declared taxonomy.
	ExitCodes []ExitCodeSpec
	// Positionals describes the accepted positional operand arity.
	Positionals []PositionalSpec
	// Subcommands lists the direct child commands under this node in
	// declaration order for dispatch, generated help, and --help-json. When
	// empty, the node is a leaf command. ValidateTree rejects a node that
	// sets both Subcommands and Handler and limits command paths to two
	// tokens below the root.
	Subcommands []*CommandSpec
	// Handler executes this command when dispatched.
	Handler Handler
	// Config is the root help and usage configuration inherited by children.
	Config Config
}

// FlagSpec describes one command or global flag row in generated help. Name is
// stored without leading dashes, Placeholder is an optional placeholder, Default is
// appended to the description when present, and Description is the operator-facing
// explanation.
// DHF-REQ: keel/requirement-21, keel/requirement-187, keel/requirement-189
type FlagSpec struct {
	// Name is the flag name without leading dashes.
	Name string
	// Placeholder is the optional value placeholder shown after the flag name.
	Placeholder string
	// Default is the optional default value shown in help.
	Default string
	// Description is the operator-facing explanation rendered under the
	// flag in generated help and in the --help-json description field. When
	// empty, only any Default, Required, RequiredWhen, or ForbiddenWhen
	// suffixes appear.
	Description string
	// Alias is an optional single-letter short flag without a leading dash.
	Alias string
	// Enum limits value flags to the listed values.
	Enum []string
	// Required marks a value flag as mandatory.
	Required bool
	// RequiredWhen marks the flag as mandatory when ANY condition holds. See
	// FlagCondition for when a condition holds and what ValidateTree demands
	// of it. Required and RequiredWhen are mutually exclusive.
	RequiredWhen []FlagCondition
	// ForbiddenWhen refuses the flag when it is supplied and any condition
	// holds. When empty, no forbidden conditions apply. Conditions follow
	// the FlagCondition rules. ValidateTree rejects a flag that sets both
	// Required and ForbiddenWhen, and rejects a flag whose RequiredWhen and
	// ForbiddenWhen can hold at the same time: both name the same condition
	// flag and either share an In value or at least one is a presence
	// condition.
	ForbiddenWhen []FlagCondition
	// Repeatable allows a string-list flag to be supplied more than once. A
	// bound flag that is not Repeatable and occurs more than once is a
	// UsageError, whether the values differ or not.
	Repeatable bool
	// StringTarget receives a parsed string flag value.
	StringTarget *string
	// BoolTarget receives a parsed bool flag value.
	BoolTarget *bool
	// StringSliceTarget receives parsed repeatable string flag values.
	StringSliceTarget *[]string
}

// FlagCondition is one condition over a sibling flag of the same CommandSpec,
// used by FlagSpec.RequiredWhen, FlagSpec.ForbiddenWhen and FlagGroup.When.
//
// A value condition (Present false) holds when the effective value of Flag is
// one of In. The effective value is the value supplied on the command line or,
// when Flag is not supplied, its Default; an absent Flag with an empty Default
// matches nothing. Flag must declare an Enum, In must be non-empty, and every
// In value must be in that Enum.
//
// A presence condition (Present true) holds when Flag is supplied on the
// command line; its Default never counts. In must be empty, and Flag needs no
// Enum, so a bool flag qualifies.
//
// ValidateTree enforces these rules, and rejects a condition that names an
// undeclared flag or a flag the condition constrains.
// DHF-REQ: keel/requirement-187, keel/requirement-189
type FlagCondition struct {
	// Flag is the condition flag name without leading dashes.
	Flag string
	// In is the set of condition-flag values that make a value condition hold.
	In []string
	// Present makes this a presence condition: it holds when Flag is supplied.
	Present bool
}

// FlagGroupKind names the presence rule a FlagGroup enforces over its members.
// DHF-REQ: keel/requirement-188
type FlagGroupKind string

// DHF-REQ: keel/requirement-188
const (
	// FlagGroupExactlyOne requires exactly one member to be supplied.
	FlagGroupExactlyOne FlagGroupKind = "exactly_one"
	// FlagGroupAtLeastOne requires one or more members to be supplied.
	FlagGroupAtLeastOne FlagGroupKind = "at_least_one"
	// FlagGroupAtMostOne refuses more than one supplied member.
	FlagGroupAtMostOne FlagGroupKind = "at_most_one"
)

// FlagGroup is a presence rule over two or more flags of one CommandSpec. A
// member counts when it is supplied on the command line; its Default never
// counts, and bool flags may be members. ValidateTree rejects an unknown Kind,
// fewer than two members, an undeclared or duplicate member, a Required
// member, a RequiredWhen member of an exactly_one or at_most_one group, and a
// When condition that breaks the FlagCondition rules or names a member.
// DHF-REQ: keel/requirement-188
type FlagGroup struct {
	// Kind is the presence rule the group enforces.
	Kind FlagGroupKind
	// Flags are the member flag names without leading dashes, in the order
	// diagnostics and help list them.
	Flags []string
	// When, when non-empty, applies the group only while ANY condition holds.
	// An empty When applies the group always.
	When []FlagCondition
}

// ExitCodeSpec describes one generated-help row in a command's public exit-code
// taxonomy.
type ExitCodeSpec struct {
	// Code is the process exit status.
	Code int `json:"code"`
	// Meaning is the operator-facing description of the status.
	Meaning string `json:"meaning"`
}

// PositionalSpec describes a named run of positional operands. Min and Max
// define the accepted arity; Max < 0 means unbounded.
type PositionalSpec struct {
	// Name identifies the operand in usage diagnostics.
	Name string
	// Min is the minimum accepted count for this operand.
	Min int
	// Max is the maximum accepted count for this operand; Max < 0 is
	// unbounded.
	Max int
}

// UsageError reports invalid CLI usage. Consumers should present its diagnostic
// to the operator and map it to exit code 2, keeping usage failures distinct
// from runtime command failures.
// DHF-REQ: keel/requirement-169
type UsageError struct {
	// Err is the underlying diagnostic presented to the user.
	Err error
}

// NewUsageError returns a UsageError with a formatted message suitable for
// direct display in CLI diagnostics.
func NewUsageError(format string, args ...any) *UsageError {
	return &UsageError{Err: fmt.Errorf(format, args...)}
}

// Error returns the usage diagnostic text, or an empty string for a nil or
// zero-value UsageError.
func (e *UsageError) Error() string {
	if e == nil || e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

// Unwrap returns the underlying usage diagnostic so callers can use errors.Is
// and errors.As with wrapped usage failures.
func (e *UsageError) Unwrap() error { return e.Err }

// ExitCode returns the process exit code for usage errors.
func (e *UsageError) ExitCode() int { return 2 }

// Start is the entry point of a keel/cli program. It parses the shared
// position-independent global flags of argv against the tree and serves every
// help output itself with keel/cli's help renderer: --help and help <topic>,
// --help-all, --help-json, --version, and the help text of a usage error — an
// invalid global flag value, an unknown flag before any command word, an
// unresolvable help topic, or a missing command on a root without
// Config.RootHandler. keel/cli picks the stream (stdout for requested help,
// stderr for a usage error), the wrap width (from keel/term for that stream)
// and the exit code. Help output is identical in every console mode and never
// passes through keel/log.
//
// When done is true, Start has served the invocation and the consumer returns
// code without running anything else. Otherwise code is zero and cfg and words
// are the runtime configuration and the command words to hand to Dispatch.
// cfg carries no help request, so a consumer has no help flag to branch on
// and no way to reach a handler with one set.
//
// A name or alias declared by the resolved command node stays in the command
// words; every undeclared global keeps its position-independent meaning.
//
// DHF-REQ: keel/requirement-172, keel/requirement-57, keel/requirement-100, keel/requirement-153, keel/requirement-155, keel/requirement-164
func (c *CommandSpec) Start(argv []string) (cfg RuntimeConfig, words []string, code int, done bool) {
	c.inheritRootConfig()
	stdout, stderr := c.helpStreams()
	cfg, words, err := c.parseGlobals(argv)
	if err == nil {
		err = c.rootUsageError(words)
	}
	if err != nil {
		c.measureHelpWidth(cfg, term.Stderr)
		fmt.Fprintf(stderr, "%s: %s\n\n", c.program(), err)
		c.writeRootHelp(stderr)
		return RuntimeConfig{}, nil, (&UsageError{}).ExitCode(), true
	}
	switch {
	case cfg.version:
		fmt.Fprintln(stdout, c.versionLine())
		return RuntimeConfig{}, nil, 0, true
	case cfg.helpAll:
		// DHF-REQ: keel/requirement-57
		c.measureHelpWidth(cfg, term.Stdout)
		c.writeAllHelp(stdout)
		return RuntimeConfig{}, nil, 0, true
	case cfg.helpJSON:
		// DHF-REQ: keel/requirement-100 — path- and mode-independent.
		if err := c.writeHelpJSON(stdout); err != nil {
			fmt.Fprintf(stderr, "%s: %s\n", c.program(), err)
			return RuntimeConfig{}, nil, 1, true
		}
		return RuntimeConfig{}, nil, 0, true
	case cfg.help:
		return RuntimeConfig{}, nil, c.serveTopicHelp(cfg, words), true
	}
	if len(words) == 0 && c.Config.RootHandler == nil {
		// A bare invocation of a program without a root action is a usage
		// error whose help text is the root help.
		c.measureHelpWidth(cfg, term.Stderr)
		c.writeRootHelp(stderr)
		return RuntimeConfig{}, nil, (&UsageError{}).ExitCode(), true
	}
	return cfg, words, 0, false
}

// serveTopicHelp writes help for path: a resolvable topic to stdout with exit
// code 0, an unresolvable one — its diagnostic and the nearest resolvable
// help — to stderr with the usage exit code. Each is wrapped to the width of
// the stream it is written to.
//
// DHF-REQ: keel/requirement-155, keel/requirement-164, keel/requirement-172
func (c *CommandSpec) serveTopicHelp(cfg RuntimeConfig, path []string) int {
	stdout, stderr := c.helpStreams()
	c.measureHelpWidth(cfg, term.Stdout)
	var help bytes.Buffer
	if err := c.writeTopicHelp(&help, path); err == nil {
		_, _ = stdout.Write(help.Bytes())
		return 0
	}
	c.measureHelpWidth(cfg, term.Stderr)
	help.Reset()
	_ = c.writeTopicHelp(&help, path)
	_, _ = stderr.Write(help.Bytes())
	return (&UsageError{}).ExitCode()
}

// rootUsageError reports an unknown flag-shaped word that precedes every
// command word. No command node can own it, so it is a usage error in the
// global flags, served by Start rather than left for Dispatch.
//
// DHF-REQ: keel/requirement-172
func (c *CommandSpec) rootUsageError(words []string) error {
	if len(words) == 0 {
		return nil
	}
	if _, matched, _ := c.match(words); len(matched) > 0 {
		return nil
	}
	if token := words[0]; len(token) > 1 && token[0] == '-' {
		return NewUsageError("unknown flag %q", token)
	}
	return nil
}

// versionLine is the --version output: Config.Version, or "unknown" when the
// tree declares none.
func (c *CommandSpec) versionLine() string {
	if c.Config.Version == "" {
		return "unknown"
	}
	return c.Config.Version
}

// helpStreams returns the help renderer's stdout and stderr: the process
// streams unless this package's tests substituted their own.
func (c *CommandSpec) helpStreams() (io.Writer, io.Writer) {
	stdout, stderr := c.Config.helpStdout, c.Config.helpStderr
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	return stdout, stderr
}

// measureHelpWidth sets the wrap width of every help page in the tree from
// the terminal capability keel/term reports for stream under cfg's policy.
//
// DHF-REQ: keel/requirement-166, keel/requirement-172
func (c *CommandSpec) measureHelpWidth(cfg RuntimeConfig, stream term.Stream) {
	c.setHelpWidth(helpWidth(term.New(cfg.TermConfig(stream))))
}

func (c *CommandSpec) setHelpWidth(width int) {
	c.Config.helpWidth = width
	for _, child := range c.Subcommands {
		child.setHelpWidth(width)
	}
}

// parseGlobals resolves the command node before parsing shared globals and
// turns a leading "help" word into a help request.
//
// DHF-REQ: keel/requirement-153, keel/requirement-155, keel/requirement-176
func (c *CommandSpec) parseGlobals(argv []string) (RuntimeConfig, []string, error) {
	consumer := newConsumerGlobalLookup(c.Config.GlobalFlags)
	cfg, words, err := parseGlobalConfig(argv, c.commandNode(argv, consumer), consumer)
	if err != nil {
		return cfg, words, err
	}
	if len(words) > 0 && words[0] == "help" {
		cfg.help = true
		words = words[1:]
	}
	return cfg, words, nil
}

// DHF-REQ: keel/requirement-57, keel/requirement-166
func parseGlobalConfig(argv []string, node *CommandSpec, consumer consumerGlobalLookup) (RuntimeConfig, []string, error) {
	cfg := RuntimeConfig{Mode: ModeHuman}
	var words []string
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if node != nil && node.declaresArg(arg) {
			words = append(words, arg)
			continue
		}
		switch arg {
		case "--mode":
			if i+1 >= len(argv) {
				return cfg, nil, NewUsageError("--mode requires one of: human, ai, json")
			}
			i++
			mode, err := ParseMode(argv[i])
			if err != nil {
				return cfg, nil, err
			}
			cfg.Mode = mode
		case "-v", "--verbose":
			cfg.Verbose = true
		case "-q", "--quiet":
			cfg.Quiet = true
		case "--color":
			if i+1 >= len(argv) {
				return cfg, nil, NewUsageError("--color requires one of: auto, always, never")
			}
			i++
			policy, err := ParseColorPolicy(argv[i])
			if err != nil {
				return cfg, nil, err
			}
			cfg.Color = policy
		case "--no-input":
			cfg.NoInput = true
		case "--plain":
			cfg.Plain = true
		case "--no-header":
			cfg.NoHeader = true
		case "-h", "--help":
			cfg.help = true
		case "--help-all":
			cfg.helpAll = true
		case "--help-json":
			// DHF-REQ: keel/requirement-100
			cfg.helpJSON = true
		case "--version":
			cfg.version = true
		default:
			if value, ok := strings.CutPrefix(arg, "--color="); ok {
				policy, err := ParseColorPolicy(value)
				if err != nil {
					return cfg, nil, err
				}
				cfg.Color = policy
				continue
			}
			matched, err := consumer.parse(arg, argv, &i)
			if err != nil {
				return cfg, nil, err
			}
			if matched {
				continue
			}
			words = append(words, arg)
		}
	}
	if cfg.Quiet && cfg.Verbose {
		return cfg, nil, NewUsageError("--quiet and --verbose are mutually exclusive")
	}
	return cfg, words, nil
}

// consumerGlobalLookup contains each consumer-global spelling that does not
// collide with a keel-owned global name or alias.
//
// DHF-REQ: keel/requirement-176
type consumerGlobalLookup struct {
	byName  map[string]FlagSpec
	byAlias map[string]FlagSpec
	// seen records each consumer global parsed so far in this argv, so a
	// repeat of a non-Repeatable flag is refused (keel/requirement-185).
	seen map[string]bool
}

func newConsumerGlobalLookup(extra []FlagSpec) consumerGlobalLookup {
	owned := make(map[string]bool)
	for _, flag := range GlobalFlagSpecs() {
		owned[flag.Name] = true
		if flag.Alias != "" {
			owned[flag.Alias] = true
		}
	}
	lookup := consumerGlobalLookup{
		byName:  make(map[string]FlagSpec),
		byAlias: make(map[string]FlagSpec),
		seen:    make(map[string]bool),
	}
	for _, flag := range extra {
		if flag.Name == "" || owned[flag.Name] {
			continue
		}
		if _, exists := lookup.byName[flag.Name]; !exists {
			lookup.byName[flag.Name] = flag
		}
		if flag.Alias != "" && !owned[flag.Alias] {
			if _, exists := lookup.byAlias[flag.Alias]; !exists {
				lookup.byAlias[flag.Alias] = flag
			}
		}
	}
	return lookup
}

func (l consumerGlobalLookup) parse(arg string, argv []string, index *int) (bool, error) {
	if strings.HasPrefix(arg, "--") {
		body := strings.TrimPrefix(arg, "--")
		name, value, hasValue := body, "", false
		if eq := strings.IndexByte(body, '='); eq >= 0 {
			name, value, hasValue = body[:eq], body[eq+1:], true
		}
		flag, ok := l.byName[name]
		if !ok {
			return false, nil
		}
		if err := l.markSeen(flag); err != nil {
			return true, err
		}
		if flag.Placeholder == "" {
			if hasValue {
				parsed, err := parseBoolFlagValue(value)
				if err != nil {
					return true, err
				}
				if flag.BoolTarget != nil {
					*flag.BoolTarget = parsed
				}
			} else if flag.BoolTarget != nil {
				*flag.BoolTarget = true
			}
			return true, nil
		}
		if !hasValue {
			if *index+1 >= len(argv) {
				return true, NewUsageError("--%s requires a value", name)
			}
			*index++
			value = argv[*index]
		}
		return true, setConsumerGlobalValue(flag, value)
	}
	if len(arg) == 2 && strings.HasPrefix(arg, "-") {
		alias := strings.TrimPrefix(arg, "-")
		flag, ok := l.byAlias[alias]
		if !ok {
			return false, nil
		}
		if err := l.markSeen(flag); err != nil {
			return true, err
		}
		if flag.Placeholder == "" {
			if flag.BoolTarget != nil {
				*flag.BoolTarget = true
			}
			return true, nil
		}
		if *index+1 >= len(argv) {
			return true, NewUsageError("-%s requires a value", alias)
		}
		*index++
		return true, setConsumerGlobalValue(flag, argv[*index])
	}
	return false, nil
}

// markSeen records one occurrence of a consumer global and refuses a second
// occurrence of a non-Repeatable one.
//
// DHF-REQ: keel/requirement-185
func (l consumerGlobalLookup) markSeen(flag FlagSpec) error {
	if l.seen[flag.Name] && !flag.Repeatable {
		return repeatedFlagError(flag)
	}
	l.seen[flag.Name] = true
	return nil
}

func setConsumerGlobalValue(flag FlagSpec, value string) error {
	if len(flag.Enum) > 0 {
		valid := false
		for _, allowed := range flag.Enum {
			if value == allowed {
				valid = true
				break
			}
		}
		if !valid {
			return NewUsageError("invalid --%s %q: expected one of: %s", flag.Name, value, strings.Join(flag.Enum, ", "))
		}
	}
	if flag.StringTarget != nil {
		*flag.StringTarget = value
	}
	return nil
}

func (c *CommandSpec) commandNode(argv []string, consumer consumerGlobalLookup) *CommandSpec {
	node := c
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		if !node.declaresArg(arg) && consumerConsumesFollowingValue(arg, consumer) && i+1 < len(argv) {
			i++
			continue
		}
		child, ok := node.Child(arg)
		if !ok {
			continue
		}
		node = child
	}
	return node
}

func consumerConsumesFollowingValue(arg string, consumer consumerGlobalLookup) bool {
	if strings.HasPrefix(arg, "--") && !strings.Contains(arg, "=") {
		flag, ok := consumer.byName[strings.TrimPrefix(arg, "--")]
		return ok && flag.Placeholder != ""
	}
	if len(arg) == 2 && strings.HasPrefix(arg, "-") {
		flag, ok := consumer.byAlias[strings.TrimPrefix(arg, "-")]
		return ok && flag.Placeholder != ""
	}
	return false
}

func (c *CommandSpec) declaresArg(arg string) bool {
	if strings.HasPrefix(arg, "--") {
		name := strings.TrimPrefix(arg, "--")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq]
		}
		_, ok := c.flagByName(name)
		return ok
	}
	if len(arg) == 2 && strings.HasPrefix(arg, "-") {
		_, ok := c.flagByAlias(strings.TrimPrefix(arg, "-"))
		return ok
	}
	return false
}

// ParseMode parses a shared console mode string case-insensitively and rejects
// unknown values with UsageError.
func ParseMode(mode string) (Mode, error) {
	switch Mode(strings.ToLower(mode)) {
	case ModeHuman:
		return ModeHuman, nil
	case ModeAI:
		return ModeAI, nil
	case ModeJSON:
		return ModeJSON, nil
	default:
		return "", NewUsageError("unknown --mode %q: expected human, ai, or json", mode)
	}
}

// Usage returns the generated usage line for this command at path. Explicit UsageSuffix
// text wins; otherwise the root Config or the command's Args/Subcommands fill in
// the command-specific suffix.
func (c *CommandSpec) Usage(path []string) string {
	program := c.program()
	if c.UsageSuffix != "" {
		return "usage: " + program + " " + c.UsageSuffix
	}
	if len(path) == 0 {
		if c.Config.ErrorUsage != "" {
			return "usage: " + c.Config.ErrorUsage
		}
		return "usage: " + program + " <command> [args]"
	}
	parts := append([]string{}, path...)
	if c.Args != "" {
		parts = append(parts, c.Args)
	} else if len(c.Subcommands) > 0 {
		parts = append(parts, subcommandAlternates(c.Subcommands))
	}
	return "usage: " + c.invocation(parts)
}

// invocation returns the full invocation path "<program> <path...>". Usage and
// the --help-all Section banner both build it here.
func (c *CommandSpec) invocation(path []string) string {
	return strings.Join(append([]string{c.program()}, path...), " ")
}

// Find returns the deepest node matching path, any unmatched remainder, and
// whether the whole path matched. It is useful for help-topic routing where a
// caller needs both the resolved command and the unresolved suffix.
func (c *CommandSpec) Find(path []string) (*CommandSpec, []string, bool) {
	if len(path) == 0 {
		return c, nil, true
	}
	for _, child := range c.Subcommands {
		if child.Name == path[0] {
			return child.Find(path[1:])
		}
	}
	return c, path, false
}

// Child returns the named direct subcommand without walking deeper into the
// tree.
func (c *CommandSpec) Child(name string) (*CommandSpec, bool) {
	for _, child := range c.Subcommands {
		if child.Name == name {
			return child, true
		}
	}
	return nil, false
}

// Dispatch invokes the deepest matching command handler. It inherits root
// Config into child nodes, runs Config.RootHandler for an empty command path
// when one is set, rejects other empty and all unknown command paths with
// UsageError, parses command-declared typed flags, validates positional arity,
// and passes the remaining positional arguments to the resolved Handler.
//
// Help that reaches Dispatch — args that Start did not see — is served by the
// help renderer as Start serves it: a "help" word and -h/--help write to
// stdout, and an unresolvable topic writes to stderr and returns UsageError.
//
// DHF-REQ: keel/requirement-100, keel/requirement-104, keel/requirement-153, keel/requirement-155, keel/requirement-169, keel/requirement-172
func (c *CommandSpec) Dispatch(ctx context.Context, args []string) error {
	c.inheritRootConfig()
	if len(args) > 0 && args[0] == "help" {
		stdout, stderr := c.helpStreams()
		var help bytes.Buffer
		err := c.writeTopicHelp(&help, args[1:])
		out := stdout
		if err != nil {
			out = stderr
		}
		_, _ = out.Write(help.Bytes())
		return err
	}
	node, matched, remaining := c.match(args)
	if helpRequestedByDispatcher(node, remaining) {
		stdout, _ := c.helpStreams()
		if node == c {
			c.writeRootHelp(stdout)
		} else {
			node.writeCommandHelp(stdout, matched)
		}
		return nil
	}
	if len(args) == 0 {
		if c.Config.RootHandler != nil {
			return c.Config.RootHandler(ctx, nil)
		}
		return &UsageError{Err: fmt.Errorf("%s", c.Usage(nil))}
	}
	if len(matched) == 0 {
		return unknownTokenError(args[0], c.Subcommands, c.Usage(nil))
	}
	if node.Handler == nil {
		if len(remaining) > 0 {
			return unknownTokenError(remaining[0], node.Subcommands, node.Usage(matched))
		}
		return &UsageError{Err: fmt.Errorf("%s", node.conciseHelp(matched))}
	}
	handlerArgs, err := node.parseCommandArgs(matched, remaining)
	if err != nil {
		return err
	}
	return node.Handler(ctx, handlerArgs)
}

// suggestionMaxDistance is the largest edit distance at which an unknown
// command word still names a sibling command as a suggestion.
const suggestionMaxDistance = 2

// unknownTokenError builds the usage diagnostic for a token that matched no
// child of the current node. A dash-prefixed token is an unconsumed flag, not a
// command word; a near-miss word names its nearest sibling.
//
// DHF-REQ: keel/requirement-169
func unknownTokenError(token string, siblings []*CommandSpec, usage string) *UsageError {
	if len(token) > 1 && token[0] == '-' {
		return &UsageError{Err: fmt.Errorf("unknown flag %q\n%s", token, usage)}
	}
	if name, ok := nearestCommand(token, siblings); ok {
		return &UsageError{Err: fmt.Errorf("unknown command %q\ndid you mean %q?\n%s", token, name, usage)}
	}
	return &UsageError{Err: fmt.Errorf("unknown command %q\n%s", token, usage)}
}

// nearestCommand returns the sibling name closest to token by edit distance
// when that distance is within suggestionMaxDistance and smaller than the
// candidate's length, so a short token never "matches" by rewriting a whole
// name. Ties resolve to declaration order.
//
// DHF-REQ: keel/requirement-169
func nearestCommand(token string, siblings []*CommandSpec) (string, bool) {
	best, bestDistance := "", suggestionMaxDistance+1
	for _, sibling := range siblings {
		d := editDistance(token, sibling.Name)
		if d < bestDistance && d < len(sibling.Name) {
			best, bestDistance = sibling.Name, d
		}
	}
	return best, best != ""
}

// editDistance is the Levenshtein distance between a and b over bytes.
func editDistance(a, b string) int {
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(b)]
}

// conciseHelp is the usage diagnostic for a handler-less group invoked without
// a subcommand: its usage line plus one summary row per child.
//
// DHF-REQ: keel/requirement-169
func (c *CommandSpec) conciseHelp(path []string) string {
	var b strings.Builder
	b.WriteString(c.Usage(path))
	b.WriteString("\n\nSubcommands:\n")
	printCategorizedCommandRows(&b, c.Subcommands, c.Config.helpWidth)
	return strings.TrimRight(b.String(), "\n")
}

func helpRequestedByDispatcher(node *CommandSpec, remaining []string) bool {
	for _, arg := range remaining {
		switch arg {
		case "--help":
			if _, declared := node.flagByName("help"); !declared {
				return true
			}
		case "-h":
			if _, declared := node.flagByAlias("h"); !declared {
				return true
			}
		}
	}
	return false
}

func (c *CommandSpec) parseCommandArgs(matched, remaining []string) ([]string, error) {
	c.applyFlagDefaults()
	seen := map[string]bool{}
	supplied := map[string][]string{}
	var handlerArgs []string
	stopOptions := false
	for i := 0; i < len(remaining); i++ {
		arg := remaining[i]
		if stopOptions || len(arg) < 2 || arg[0] != '-' || arg == "-" {
			handlerArgs = append(handlerArgs, arg)
			continue
		}
		if arg == "--" {
			stopOptions = true
			continue
		}
		if strings.HasPrefix(arg, "--") {
			consumed, passthrough, err := c.parseLongFlag(arg, remaining, &i, seen, supplied)
			if err != nil {
				return nil, err
			}
			if !consumed {
				handlerArgs = append(handlerArgs, passthrough...)
			}
			continue
		}
		consumed, passthrough, err := c.parseShortFlags(arg, remaining, &i, seen, supplied)
		if err != nil {
			return nil, err
		}
		if !consumed {
			handlerArgs = append(handlerArgs, passthrough...)
		}
	}
	if err := c.checkRequiredFlags(seen, supplied, matched); err != nil {
		return nil, err
	}
	if err := c.checkForbiddenFlags(seen, supplied, matched); err != nil {
		return nil, err
	}
	if err := c.checkFlagGroups(seen, supplied, matched); err != nil {
		return nil, err
	}
	if err := c.validatePositionals(matched, handlerArgs); err != nil {
		return nil, err
	}
	return handlerArgs, nil
}

func (c *CommandSpec) applyFlagDefaults() {
	for _, f := range c.Flags {
		switch {
		case f.StringTarget != nil:
			*f.StringTarget = f.Default
		case f.BoolTarget != nil:
			*f.BoolTarget = f.Default == "true"
		case f.StringSliceTarget != nil:
			*f.StringSliceTarget = nil
			if f.Default != "" {
				*f.StringSliceTarget = append(*f.StringSliceTarget, f.Default)
			}
		}
	}
}

func (c *CommandSpec) parseLongFlag(arg string, remaining []string, index *int, seen map[string]bool, supplied map[string][]string) (bool, []string, error) {
	body := strings.TrimPrefix(arg, "--")
	name, value, hasValue := body, "", false
	if eq := strings.IndexByte(body, '='); eq >= 0 {
		name, value, hasValue = body[:eq], body[eq+1:], true
	}
	flag, ok := c.flagByName(name)
	if !ok {
		return false, nil, &UsageError{Err: fmt.Errorf("unknown flag %q", arg)}
	}
	if !flag.hasTarget() {
		return false, []string{arg}, nil
	}
	if seen[flag.Name] && !flag.Repeatable {
		return false, nil, repeatedFlagError(flag)
	}
	if flag.BoolTarget != nil {
		if hasValue {
			parsed, err := parseBoolFlagValue(value)
			if err != nil {
				return false, nil, err
			}
			*flag.BoolTarget = parsed
		} else {
			*flag.BoolTarget = true
		}
		seen[flag.Name] = true
		return true, nil, nil
	}
	if !hasValue {
		if *index+1 >= len(remaining) {
			return false, nil, &UsageError{Err: fmt.Errorf("--%s requires a value", name)}
		}
		*index++
		value = remaining[*index]
	}
	if err := flag.setValue(value); err != nil {
		return false, nil, err
	}
	seen[flag.Name] = true
	supplied[flag.Name] = append(supplied[flag.Name], value)
	return true, nil, nil
}

func (c *CommandSpec) parseShortFlags(arg string, remaining []string, index *int, seen map[string]bool, supplied map[string][]string) (bool, []string, error) {
	body := strings.TrimPrefix(arg, "-")
	if body == "" {
		return false, []string{arg}, nil
	}
	for pos := 0; pos < len(body); pos++ {
		alias := body[pos : pos+1]
		flag, ok := c.flagByAlias(alias)
		if !ok {
			return false, nil, &UsageError{Err: fmt.Errorf("unknown flag %q", "-"+alias)}
		}
		if !flag.hasTarget() {
			return false, []string{arg}, nil
		}
		if seen[flag.Name] && !flag.Repeatable {
			return false, nil, repeatedFlagError(flag)
		}
		if flag.BoolTarget != nil {
			*flag.BoolTarget = true
			seen[flag.Name] = true
			continue
		}
		if len(body) > 1 {
			return false, nil, &UsageError{Err: fmt.Errorf("flag -%s requires a separate value", alias)}
		}
		if *index+1 >= len(remaining) {
			return false, nil, &UsageError{Err: fmt.Errorf("-%s requires a value", alias)}
		}
		*index++
		if err := flag.setValue(remaining[*index]); err != nil {
			return false, nil, err
		}
		seen[flag.Name] = true
		supplied[flag.Name] = append(supplied[flag.Name], remaining[*index])
	}
	return true, nil, nil
}

// repeatedFlagError is the UsageError for a second occurrence of a bound flag
// that is not Repeatable.
//
// DHF-REQ: keel/requirement-185
func repeatedFlagError(flag FlagSpec) error {
	return NewUsageError("--%s given more than once", flag.Name)
}

// checkRequiredFlags enforces Required and RequiredWhen. seen holds every
// supplied bound flag and supplied the command-line values of each supplied
// value flag; an absent condition flag falls back to its Default, never to its
// target, which a consumer may preset.
//
// DHF-REQ: keel/requirement-187, keel/requirement-188
func (c *CommandSpec) checkRequiredFlags(seen map[string]bool, supplied map[string][]string, matched []string) error {
	for _, f := range c.Flags {
		if seen[f.Name] {
			continue
		}
		if f.Required {
			return &UsageError{Err: fmt.Errorf("required flag --%s missing\n%s", f.Name, c.Usage(matched))}
		}
		if holds, ok := c.firstHolding(f.RequiredWhen, seen, supplied); ok {
			return &UsageError{Err: fmt.Errorf("required flag --%s missing (required when %s)\n%s", f.Name, holds, c.Usage(matched))}
		}
	}
	return nil
}

// checkForbiddenFlags enforces ForbiddenWhen: a supplied flag is refused while
// any of its conditions holds. Flags are checked in declaration order.
//
// DHF-REQ: keel/requirement-189
func (c *CommandSpec) checkForbiddenFlags(seen map[string]bool, supplied map[string][]string, matched []string) error {
	for _, f := range c.Flags {
		if !seen[f.Name] {
			continue
		}
		if holds, ok := c.firstHolding(f.ForbiddenWhen, seen, supplied); ok {
			return &UsageError{Err: fmt.Errorf("--%s not allowed when %s\n%s", f.Name, holds, c.Usage(matched))}
		}
	}
	return nil
}

// checkFlagGroups enforces FlagGroups in declaration order. Membership counts
// supplied flags only, and diagnostics list members in group order.
//
// DHF-REQ: keel/requirement-188
func (c *CommandSpec) checkFlagGroups(seen map[string]bool, supplied map[string][]string, matched []string) error {
	for _, g := range c.FlagGroups {
		suffix := ""
		if len(g.When) > 0 {
			holds, ok := c.firstHolding(g.When, seen, supplied)
			if !ok {
				continue
			}
			suffix = " (when " + holds + ")"
		}
		var present []string
		for _, name := range g.Flags {
			if seen[name] {
				present = append(present, "--"+name)
			}
		}
		var msg string
		switch {
		case len(present) == 0 && g.Kind == FlagGroupExactlyOne:
			msg = "exactly one of " + groupMemberList(g, ", ") + " required"
		case len(present) == 0 && g.Kind == FlagGroupAtLeastOne:
			msg = "at least one of " + groupMemberList(g, ", ") + " required"
		case len(present) >= 2 && g.Kind != FlagGroupAtLeastOne:
			msg = present[0] + " and " + present[1] + " are mutually exclusive"
		default:
			continue
		}
		return &UsageError{Err: fmt.Errorf("%s%s\n%s", msg, suffix, c.Usage(matched))}
	}
	return nil
}

// groupMemberList renders the group's members as "--a<sep>--b" in group order.
func groupMemberList(g FlagGroup, sep string) string {
	names := make([]string, 0, len(g.Flags))
	for _, name := range g.Flags {
		names = append(names, "--"+name)
	}
	return strings.Join(names, sep)
}

// firstHolding returns the diagnostic phrase of the first condition in conditions
// that holds: "--b is x" with the matched value, or "--b is supplied".
func (c *CommandSpec) firstHolding(conditions []FlagCondition, seen map[string]bool, supplied map[string][]string) (string, bool) {
	for _, cond := range conditions {
		if cond.Present {
			if seen[cond.Flag] {
				return "--" + cond.Flag + " is supplied", true
			}
			continue
		}
		if value, ok := c.conditionMatch(cond, supplied); ok {
			return "--" + cond.Flag + " is " + value, true
		}
	}
	return "", false
}

// conditionMatch reports whether the value condition cond holds and, when it
// does, the effective condition-flag value that matched.
func (c *CommandSpec) conditionMatch(cond FlagCondition, supplied map[string][]string) (string, bool) {
	values, ok := supplied[cond.Flag]
	if !ok {
		flag, declared := c.flagByName(cond.Flag)
		if !declared || flag.Default == "" {
			return "", false
		}
		values = []string{flag.Default}
	}
	for _, v := range values {
		if slices.Contains(cond.In, v) {
			return v, true
		}
	}
	return "", false
}

func (c *CommandSpec) validatePositionals(matched, args []string) error {
	if len(c.Positionals) == 0 {
		return nil
	}
	min, max := 0, 0
	unbounded := false
	for _, spec := range c.Positionals {
		min += spec.Min
		if spec.Max < 0 {
			unbounded = true
			continue
		}
		max += spec.Max
	}
	if len(args) < min || (!unbounded && len(args) > max) {
		return &UsageError{Err: fmt.Errorf("invalid positional arity: got %d, want %s\n%s", len(args), c.positionalArityText(), c.Usage(matched))}
	}
	return nil
}

func (c *CommandSpec) positionalArityText() string {
	parts := make([]string, 0, len(c.Positionals))
	for _, spec := range c.Positionals {
		name := spec.Name
		if name == "" {
			name = "arg"
		}
		switch {
		case spec.Min == spec.Max:
			parts = append(parts, fmt.Sprintf("%d %s", spec.Min, name))
		case spec.Max < 0:
			parts = append(parts, fmt.Sprintf("at least %d %s", spec.Min, name))
		default:
			parts = append(parts, fmt.Sprintf("%d-%d %s", spec.Min, spec.Max, name))
		}
	}
	return strings.Join(parts, ", ")
}

func (c *CommandSpec) flagByName(name string) (FlagSpec, bool) {
	for _, f := range c.Flags {
		if f.Name == name {
			return f, true
		}
	}
	return FlagSpec{}, false
}

func (c *CommandSpec) flagByAlias(alias string) (FlagSpec, bool) {
	for _, f := range c.Flags {
		if f.Alias == alias {
			return f, true
		}
	}
	return FlagSpec{}, false
}

func (f FlagSpec) hasTarget() bool {
	return f.StringTarget != nil || f.BoolTarget != nil || f.StringSliceTarget != nil
}

func (f FlagSpec) setValue(value string) error {
	if len(f.Enum) > 0 {
		ok := false
		for _, allowed := range f.Enum {
			if value == allowed {
				ok = true
				break
			}
		}
		if !ok {
			return &UsageError{Err: fmt.Errorf("invalid --%s %q: expected one of: %s", f.Name, value, strings.Join(f.Enum, ", "))}
		}
	}
	switch {
	case f.StringTarget != nil:
		*f.StringTarget = value
	case f.StringSliceTarget != nil:
		if !f.Repeatable && len(*f.StringSliceTarget) > 0 {
			*f.StringSliceTarget = nil
		}
		*f.StringSliceTarget = append(*f.StringSliceTarget, value)
	default:
		return &UsageError{Err: fmt.Errorf("--%s does not accept a value", f.Name)}
	}
	return nil
}

func parseBoolFlagValue(value string) (bool, error) {
	switch value {
	case "true", "1", "yes", "on":
		return true, nil
	case "false", "0", "no", "off":
		return false, nil
	default:
		return false, &UsageError{Err: fmt.Errorf("invalid bool flag value %q", value)}
	}
}

func (c *CommandSpec) match(path []string) (*CommandSpec, []string, []string) {
	node := c
	var matched []string
	for len(path) > 0 {
		child, ok := node.Child(path[0])
		if !ok {
			break
		}
		node = child
		matched = append(matched, path[0])
		path = path[1:]
	}
	return node, matched, path
}

// ValidateTree checks keel's first-party command-tree invariants: the root
// declares a non-empty Config.Program, command paths are at most two tokens
// below the program, nodes do not mix a handler with children, and any bare
// verb a UsageSuffix string enumerates directly after a namespace path resolves to a
// child node.
//
// The root Config.Program check is a Config identity invariant rather than a
// tree-shape one: it is the enforcement point that makes the one-program-per-
// tree contract checkable where the mistake is made, since consumers already
// call ValidateTree at startup and keel-dev ci calls it as a gate step.
// Descendants cannot violate it independently — inheritance overwrites their
// value with the root's — so the check is root-only.
//
// DHF-REQ: keel/requirement-106, keel/requirement-104, keel/requirement-152, keel/requirement-154
func (c *CommandSpec) ValidateTree() error {
	return c.validateTree(nil, true)
}

func (c *CommandSpec) validateTree(path []string, root bool) error {
	if root && c.Config.Program == "" {
		return fmt.Errorf("root command tree declares an empty Config.Program: set Config.Program to the executable name")
	}
	if !root && len(path) > 2 {
		return fmt.Errorf("command path %q exceeds maximum depth 2", strings.Join(path, " "))
	}
	if c.Handler != nil && len(c.Subcommands) > 0 {
		return fmt.Errorf("command %q mixes a handler with child commands", commandPath(path, c.Name))
	}
	if !root && c.Handler == nil && len(c.Subcommands) == 0 {
		return fmt.Errorf("command %q is neither a namespace nor a leaf with a handler", strings.Join(path, " "))
	}
	for _, child := range c.Subcommands {
		if child == nil {
			return fmt.Errorf("command %q declares a nil child command", commandPath(path, c.Name))
		}
	}
	if root {
		if err := c.validateHelpOnlyTopicCollisions(); err != nil {
			return err
		}
	}
	if err := c.validateUseEnumeratedVerbNodes(path); err != nil {
		return err
	}
	if err := c.validateFlagConditions(path); err != nil {
		return err
	}
	for _, child := range c.Subcommands {
		childPath := append(append([]string{}, path...), child.Name)
		if err := child.validateTree(childPath, false); err != nil {
			return err
		}
	}
	return nil
}

func (c *CommandSpec) validateUseEnumeratedVerbNodes(path []string) error {
	if c.UsageSuffix == "" || len(path) == 0 {
		return nil
	}
	fields := strings.Fields(c.UsageSuffix)
	if len(fields) <= len(path) {
		return nil
	}
	for i, part := range path {
		if fields[i] != part {
			return nil
		}
	}
	candidate := fields[len(path)]
	if !isBareVerbAlternation(candidate) {
		return nil
	}
	for _, verb := range strings.Split(candidate, "|") {
		ok := false
		for _, child := range c.Subcommands {
			if child != nil && child.Name == verb {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Errorf("command %q UsageSuffix enumerates verb %q that is not a child command", strings.Join(path, " "), verb)
		}
	}
	return nil
}

// validateFlagConditions checks every RequiredWhen and ForbiddenWhen
// condition and every FlagGroup against the flags this same CommandSpec
// declares; global flags are out of scope.
//
// DHF-REQ: keel/requirement-187, keel/requirement-188, keel/requirement-189
func (c *CommandSpec) validateFlagConditions(path []string) error {
	cmd := commandPath(path, c.Name)
	for _, f := range c.Flags {
		if f.Required && len(f.RequiredWhen) > 0 {
			return fmt.Errorf("command %q flag --%s sets both Required and RequiredWhen", cmd, f.Name)
		}
		if f.Required && len(f.ForbiddenWhen) > 0 {
			return fmt.Errorf("command %q flag --%s sets both Required and ForbiddenWhen", cmd, f.Name)
		}
		for _, cond := range f.RequiredWhen {
			if err := c.validateCondition(fmt.Sprintf("command %q flag --%s RequiredWhen", cmd, f.Name), cond, []string{f.Name}); err != nil {
				return err
			}
		}
		for _, cond := range f.ForbiddenWhen {
			if err := c.validateCondition(fmt.Sprintf("command %q flag --%s ForbiddenWhen", cmd, f.Name), cond, []string{f.Name}); err != nil {
				return err
			}
		}
		for _, req := range f.RequiredWhen {
			for _, forb := range f.ForbiddenWhen {
				if conditionsOverlap(req, forb) {
					return fmt.Errorf("command %q flag --%s RequiredWhen and ForbiddenWhen on --%s can hold at once", cmd, f.Name, req.Flag)
				}
			}
		}
	}
	for i, g := range c.FlagGroups {
		if err := c.validateFlagGroup(fmt.Sprintf("command %q flag group %d (%s)", cmd, i+1, g.Kind), g); err != nil {
			return err
		}
	}
	return nil
}

// validateCondition checks one FlagCondition. owner names the command and the
// declaration that carries the condition; constrained lists the flags the
// condition constrains, which it must not name.
//
// DHF-REQ: keel/requirement-187, keel/requirement-188, keel/requirement-189
func (c *CommandSpec) validateCondition(owner string, cond FlagCondition, constrained []string) error {
	if slices.Contains(constrained, cond.Flag) {
		return fmt.Errorf("%s names --%s, a flag it constrains", owner, cond.Flag)
	}
	target, ok := c.flagByName(cond.Flag)
	if !ok {
		return fmt.Errorf("%s names undeclared flag %q", owner, cond.Flag)
	}
	if cond.Present {
		if len(cond.In) > 0 {
			return fmt.Errorf("%s on --%s sets both Present and an In set", owner, cond.Flag)
		}
		return nil
	}
	if len(target.Enum) == 0 {
		return fmt.Errorf("%s names --%s, which declares no Enum", owner, cond.Flag)
	}
	if len(cond.In) == 0 {
		return fmt.Errorf("%s on --%s has an empty In set", owner, cond.Flag)
	}
	for _, v := range cond.In {
		if !slices.Contains(target.Enum, v) {
			return fmt.Errorf("%s on --%s names value %q outside its Enum", owner, cond.Flag, v)
		}
	}
	return nil
}

// conditionsOverlap reports whether two conditions on one flag can hold at
// the same time: either is a presence condition (supplying any In value of the
// other also supplies the flag), or both are value conditions sharing an In
// value.
func conditionsOverlap(a, b FlagCondition) bool {
	if a.Flag != b.Flag {
		return false
	}
	if a.Present || b.Present {
		return true
	}
	for _, v := range a.In {
		if slices.Contains(b.In, v) {
			return true
		}
	}
	return false
}

// validateFlagGroup checks one FlagGroup. owner names the command and group.
//
// DHF-REQ: keel/requirement-188
func (c *CommandSpec) validateFlagGroup(owner string, g FlagGroup) error {
	switch g.Kind {
	case FlagGroupExactlyOne, FlagGroupAtLeastOne, FlagGroupAtMostOne:
	default:
		return fmt.Errorf("%s has unknown Kind %q", owner, g.Kind)
	}
	if len(g.Flags) < 2 {
		return fmt.Errorf("%s has %d members, want at least 2", owner, len(g.Flags))
	}
	for i, name := range g.Flags {
		flag, ok := c.flagByName(name)
		if !ok {
			return fmt.Errorf("%s names undeclared flag %q", owner, name)
		}
		if slices.Contains(g.Flags[:i], name) {
			return fmt.Errorf("%s lists --%s more than once", owner, name)
		}
		if flag.Required {
			return fmt.Errorf("%s member --%s is Required", owner, name)
		}
		if g.Kind != FlagGroupAtLeastOne && len(flag.RequiredWhen) > 0 {
			return fmt.Errorf("%s member --%s sets RequiredWhen", owner, name)
		}
	}
	for _, cond := range g.When {
		if err := c.validateCondition(owner+" When", cond, g.Flags); err != nil {
			return err
		}
	}
	return nil
}

func (c *CommandSpec) validateHelpOnlyTopicCollisions() error {
	for _, topic := range helpOnlyTopics() {
		if _, ok := c.Child(topic.Name); ok {
			return fmt.Errorf("command %q shadows help-only topic %q", topic.Name, topic.Name)
		}
	}
	return nil
}

func isBareVerbAlternation(token string) bool {
	if token == "" {
		return false
	}
	for _, part := range strings.Split(token, "|") {
		if !isBareVerb(part) {
			return false
		}
	}
	return true
}

func isBareVerb(token string) bool {
	if token == "" {
		return false
	}
	for i, r := range token {
		switch {
		case r >= 'a' && r <= 'z':
		case i > 0 && r >= '0' && r <= '9':
		case i > 0 && r == '-':
		default:
			return false
		}
	}
	return true
}

func commandPath(path []string, fallback string) string {
	if len(path) > 0 {
		return strings.Join(path, " ")
	}
	return fallback
}

// GlobalFlagSpecs returns the canonical help rows for the shared global flags
// Start parses. keel owns these names and descriptions so root help cannot
// drift from the parser; a consumer's Config.GlobalFlags contributes its own
// additional binary-specific globals to both parsing and help. The order mirrors
// the global flag parser.
// It is the one source for every help surface that names a global flag: the root
// usage synopsis, the Global flags section, and the --help-json root entry. Each
// accepted spelling is listed: Name for the long form, Alias for the short form,
// and Enum for a value flag's value set.
//
// DHF-REQ: keel/requirement-100, keel/requirement-101, keel/requirement-166
func GlobalFlagSpecs() []FlagSpec {
	return []FlagSpec{
		{Name: "mode", Placeholder: "human|ai|json", Default: "human", Enum: []string{"human", "ai", "json"}, Description: "Select the console output protocol."},
		{Name: "verbose", Alias: "v", Description: "Include debug-level console detail."},
		{Name: "quiet", Alias: "q", Description: "Show only warnings and errors on the console; log files are unchanged."},
		{Name: "color", Placeholder: "auto|always|never", Default: "auto", Enum: []string{"auto", "always", "never"}, Description: "Set the console color policy; an explicit value outranks NO_COLOR."},
		{Name: "no-input", Description: "Never prompt for input."},
		{Name: "plain", Description: "Pipeline output: no color, no animation, and no prompting."},
		{Name: "no-header", Description: "Suppress the run header for machine protocol consumers."},
		{Name: "help", Alias: "h", Description: "Print generated help and exit."},
		{Name: "help-all", Description: "Print root help plus every command topic and exit."},
		{Name: "help-json", Description: "Print the full command tree as a JSON inventory and exit."},
		{Name: "version", Description: "Print version and exit."},
	}
}

// modeHelpLines returns the canonical --mode ai|json output-mode description keel
// owns. The help-only mode topic emits these lines so the mode protocol is
// documented once from keel; a consumer's Config.ModeHelp contributes only
// additional binary-specific lines (for example, where it writes structured
// logs).
//
// DHF-REQ: keel/requirement-101
func modeHelpLines() []string {
	return []string{
		"human renders plain console output.",
		"ai emits sparse AI-readable records.",
		"json emits full JSON log records.",
	}
}

// mergeGlobalFlags returns keel's canonical global flag rows followed by any
// consumer-supplied globals that are not keel-owned. Keel-owned names and
// aliases are rendered only with their canonical keel flag.
//
// DHF-REQ: keel/requirement-101, keel/requirement-176
func mergeGlobalFlags(extra []FlagSpec) []FlagSpec {
	canonical := GlobalFlagSpecs()
	owned := make(map[string]bool, len(canonical))
	for _, f := range canonical {
		owned[f.Name] = true
		if f.Alias != "" {
			owned[f.Alias] = true
		}
	}
	merged := append([]FlagSpec{}, canonical...)
	for _, f := range extra {
		if owned[f.Name] {
			continue
		}
		if owned[f.Alias] {
			f.Alias = ""
		}
		merged = append(merged, f)
	}
	return merged
}

// mergeModeHelp returns keel's canonical output-mode lines followed by any
// consumer-supplied lines not already present, so the mode protocol is described
// once from keel and legacy consumer duplicates do not double-render.
//
// DHF-REQ: keel/requirement-101
func mergeModeHelp(extra []string) []string {
	canonical := modeHelpLines()
	seen := make(map[string]bool, len(canonical))
	for _, line := range canonical {
		seen[line] = true
	}
	merged := append([]string{}, canonical...)
	for _, line := range extra {
		if seen[line] {
			continue
		}
		seen[line] = true
		merged = append(merged, line)
	}
	return merged
}

type helpOnlyTopic struct {
	Name    string
	Summary string
	Lines   func(Config) []string
}

// helpOnlyTopics returns keel-owned generated help pages that are findable by
// writeTopicHelp and inventory renderers without becoming runnable commands.
//
// DHF-REQ: keel/requirement-101
func helpOnlyTopics() []helpOnlyTopic {
	return []helpOnlyTopic{
		{
			Name:    "mode",
			Summary: "Describe --mode output protocols.",
			Lines: func(cfg Config) []string {
				return mergeModeHelp(cfg.ModeHelp)
			},
		},
	}
}

// helpSection selects how a help page opens. The zero value is a standalone
// page: identity line, then the page title. A composite section is one part of
// the --help-all dump: the dump's Header banner already carries the identity
// line, so the section drops it, and a non-empty banner replaces the page title
// with the keel/log Section help edition naming the full invocation path.
type helpSection struct {
	composite bool
	banner    string
}

// renderHelpHeader writes the header every help page shares: the
// "<program> v<version>" identity line from Config.Version, then what was asked
// for — a title line with its indented summary on a command topic, or the root
// summary paragraph at root — then the Usage: block. Both renderers call it, so
// the identity line and the header ordering have one source and root help reads
// the same way as every topic below it. The identity line is omitted whenever
// Config.Version is empty. Inside the composite dump (section.composite) the
// identity line is left to the dump's Header banner and section.banner stands
// in for the title.
//
// DHF-REQ: keel/requirement-111, keel/requirement-149, keel/requirement-57
func (c *CommandSpec) renderHelpHeader(w io.Writer, section helpSection, title, summary string, usage []string) {
	wrote := false
	switch {
	case section.composite:
		// The dump's Header banner precedes the root section and the Section
		// banner precedes every later one, so something is always above.
		wrote = true
		if section.banner != "" {
			_ = logging.WriteSectionBanner(w, section.banner)
			title = section.banner
		}
	default:
		if c.Config.Version != "" {
			fmt.Fprintf(w, "%s v%s\n", c.program(), c.Config.Version)
			wrote = true
		}
		if title != "" {
			if wrote {
				fmt.Fprintln(w)
			}
			fmt.Fprintln(w, title)
			wrote = true
		}
	}
	if summary != "" {
		if title != "" {
			printWrapped(w, "  ", "  ", summary, c.Config.helpWidth)
		} else {
			if wrote {
				fmt.Fprintln(w)
			}
			printWrapped(w, "", "", summary, c.Config.helpWidth)
		}
		wrote = true
	}
	if wrote {
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "Usage:")
	for _, line := range usage {
		if line != "" {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}

// helpTitle names the command topic a help page was opened for. The word
// "commands" is claimed only by a node that declares at least one subcommand;
// the check sits here, above the title, rather than below the blocks the title
// introduces, so a leaf verb is never titled as if it carried commands.
//
// DHF-REQ: keel/requirement-149
func (c *CommandSpec) helpTitle(path []string) string {
	title := strings.Join(path, " ")
	if len(c.Subcommands) > 0 {
		return title + " commands:"
	}
	return title + ":"
}

// writeRootHelp writes generated root help from Config, global flags,
// first-level command summaries, trailing guidance, and help-only topic summaries.
// The global flag rows and the --mode ai|json output-mode description are
// keel-owned (GlobalFlagSpecs, modeHelpLines); Config.GlobalFlags and
// Config.ModeHelp are additive — consumer-only extras rendered after keel's
// canonical entries, with any keel-owned re-declarations de-duped.
//
// DHF-REQ: keel/requirement-101, keel/requirement-111
func (c *CommandSpec) writeRootHelp(w io.Writer) {
	c.inheritRootConfig()
	c.renderRootHelp(w, helpSection{})
}

func (c *CommandSpec) renderRootHelp(w io.Writer, section helpSection) {
	usage := append(wrapSynopsis(c.rootSynopsisParts(), c.Config.helpWidth-2), c.Config.HelpUsage, c.Config.CommandHelpUsage)
	c.renderHelpHeader(w, section, "", c.Config.RootSummary, usage)
	if globals := mergeGlobalFlags(c.Config.GlobalFlags); len(globals) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Global flags:")
		printFlagRows(w, globals, c.Config.helpWidth)
	}
	if len(c.Subcommands) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Commands:")
		printCategorizedCommandRows(w, c.Subcommands, c.Config.helpWidth)
	}
	if c.Config.Trailing != "" {
		fmt.Fprintln(w)
		printWrapped(w, "", "", c.Config.Trailing, c.Config.helpWidth)
	}
	if topics := helpOnlyTopics(); len(topics) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Topics:")
		printHelpOnlyTopicRows(w, topics)
	}
}

// rootSynopsisParts returns the root usage synopsis as unbreakable parts: the
// program, one bracketed segment per global flag, then the command words. The
// flag segments derive from GlobalFlagSpecs plus Config.GlobalFlags, so the
// synopsis lists every accepted spelling ("[-q|--quiet]", "[--color
// auto|always|never]"). The command words are optional when the root is
// invocable through Config.RootHandler.
//
// DHF-REQ: keel/requirement-101
func (c *CommandSpec) rootSynopsisParts() []string {
	parts := []string{c.program()}
	for _, f := range mergeGlobalFlags(c.Config.GlobalFlags) {
		spelling := "--" + f.Name
		if f.Alias != "" {
			spelling = "-" + f.Alias + "|" + spelling
		}
		if f.Placeholder != "" {
			spelling += " " + f.Placeholder
		}
		parts = append(parts, "["+spelling+"]")
	}
	if len(c.Subcommands) > 0 {
		if c.Config.RootHandler != nil {
			parts = append(parts, "[<command> [args]]")
		} else {
			parts = append(parts, "<command> [args]")
		}
	}
	return parts
}

// wrapSynopsis packs synopsis parts into lines no wider than width, never
// splitting a part. Continuation lines are indented past the program name.
// Zero or negative width yields one line.
func wrapSynopsis(parts []string, width int) []string {
	if len(parts) == 0 {
		return nil
	}
	indent := strings.Repeat(" ", len(parts[0])+1)
	var lines []string
	line := parts[0]
	for _, part := range parts[1:] {
		if width > 0 && len(line)+1+len(part) > width {
			lines = append(lines, line)
			line = indent + part
			continue
		}
		line += " " + part
	}
	return append(lines, line)
}

// writeTopicHelp writes help for the command path or root help when path is
// empty. Unknown topics render a diagnostic followed by nearest resolvable help
// and return UsageError.
//
// DHF-REQ: keel/requirement-155
func (c *CommandSpec) writeTopicHelp(w io.Writer, path []string) error {
	c.inheritRootConfig()
	node, topic, matched, remaining, ok := c.findTopic(path, true)
	if !ok || len(remaining) > 0 {
		fmt.Fprintf(w, "unknown help topic %q\n", strings.Join(path, " "))
		if topic != nil {
			c.renderHelpOnlyTopic(w, *topic)
		} else if node == c {
			c.writeRootHelp(w)
		} else {
			node.writeCommandHelp(w, matched)
		}
		return NewUsageError("unknown help topic %q", strings.Join(path, " "))
	}
	if node == c {
		if topic != nil {
			c.renderHelpOnlyTopic(w, *topic)
			return nil
		}
		c.writeRootHelp(w)
		return nil
	}
	node.writeCommandHelp(w, path)
	return nil
}

func (c *CommandSpec) findTopic(path []string, root bool) (*CommandSpec, *helpOnlyTopic, []string, []string, bool) {
	if len(path) == 0 {
		return c, nil, nil, nil, true
	}
	for _, child := range c.Subcommands {
		if child.Name == path[0] {
			node, topic, matched, remaining, ok := child.findTopic(path[1:], false)
			return node, topic, append([]string{path[0]}, matched...), remaining, ok
		}
	}
	if root {
		if topic, ok := findHelpOnlyTopic(path[0]); ok {
			if len(path) == 1 {
				return c, topic, []string{path[0]}, nil, true
			}
			return c, topic, []string{path[0]}, path[1:], true
		}
	}
	return c, nil, nil, path, false
}

func printHelpOnlyTopicRows(w io.Writer, topics []helpOnlyTopic) {
	width := 0
	for _, topic := range topics {
		if len(topic.Name) > width {
			width = len(topic.Name)
		}
	}
	for _, topic := range topics {
		fmt.Fprintf(w, "  %-*s  %s\n", width, topic.Name, topic.Summary)
	}
}

func findHelpOnlyTopic(name string) (*helpOnlyTopic, bool) {
	topics := helpOnlyTopics()
	for i := range topics {
		if topics[i].Name == name {
			return &topics[i], true
		}
	}
	return nil, false
}

func (c *CommandSpec) renderHelpOnlyTopic(w io.Writer, topic helpOnlyTopic) {
	c.renderHelpOnlyTopicSection(w, helpSection{}, topic)
}

func (c *CommandSpec) renderHelpOnlyTopicSection(w io.Writer, section helpSection, topic helpOnlyTopic) {
	c.renderHelpHeader(w, section, topic.Name+":", topic.Summary, []string{c.program() + " help " + topic.Name})
	if lines := topic.Lines(c.Config); len(lines) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Output mode:")
		for _, line := range lines {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}

// writeAllHelp writes generated root help followed by command-topic help for
// every command in the tree exactly once, depth-first in declaration order, then
// every keel-owned help-only topic — as one composite dump, not a join of
// standalone pages. The dump opens with the keel/log Header help edition around
// the "<program> v<version>" identity line (the program alone when
// Config.Version is empty), exactly once. Every section after the root opens
// with one blank line and the keel/log Section help edition naming the full
// invocation path ("<program> <command path>", "<program> help <topic>"), which
// replaces the standalone page title. Section bodies stay flush-left.
// Standalone pages are rendered by the same page renderers and are unchanged.
//
// DHF-REQ: keel/requirement-57
func (c *CommandSpec) writeAllHelp(w io.Writer) {
	c.inheritRootConfig()
	identity := c.program()
	if c.Config.Version != "" {
		identity += " v" + c.Config.Version
	}
	_ = logging.WriteHeaderBanner(w, identity)
	c.renderRootHelp(w, helpSection{composite: true})
	for _, child := range c.Subcommands {
		child.renderAllCommandHelp(w, []string{child.Name})
	}
	for _, topic := range helpOnlyTopics() {
		fmt.Fprintln(w)
		c.renderHelpOnlyTopicSection(w, helpSection{composite: true, banner: c.program() + " help " + topic.Name}, topic)
	}
}

// renderAllCommandHelp writes one composite section per node, depth-first:
// a blank line, then the node's page opened by its Section banner.
func (c *CommandSpec) renderAllCommandHelp(w io.Writer, path []string) {
	fmt.Fprintln(w)
	c.renderCommandHelp(w, helpSection{composite: true, banner: c.invocation(path)}, path)
	for _, child := range c.Subcommands {
		childPath := append(append([]string{}, path...), child.Name)
		child.renderAllCommandHelp(w, childPath)
	}
}

// helpJSONFlag is the JSON element shape for one flag row in the structured
// help inventory. required is always present; required_when and
// forbidden_when are present only when the flag declares such conditions.
//
// DHF-REQ: keel/requirement-186, keel/requirement-189
type helpJSONFlag struct {
	Name          string              `json:"name"`
	Aliases       []string            `json:"aliases,omitempty"`
	Placeholder   string              `json:"value"`
	Enum          []string            `json:"enum,omitempty"`
	Default       string              `json:"default"`
	Description   string              `json:"description"`
	Required      bool                `json:"required"`
	RequiredWhen  []helpJSONCondition `json:"required_when,omitempty"`
	ForbiddenWhen []helpJSONCondition `json:"forbidden_when,omitempty"`
}

// helpJSONCondition is the JSON shape of one FlagCondition: a value condition
// carries in and no present key, a presence condition carries present true
// and no in key.
//
// DHF-REQ: keel/requirement-186, keel/requirement-188
type helpJSONCondition struct {
	Flag    string   `json:"flag"`
	In      []string `json:"in,omitempty"`
	Present bool     `json:"present,omitempty"`
}

// helpJSONFlagGroup is the JSON shape of one FlagGroup; when is present only
// for a conditioned group.
//
// DHF-REQ: keel/requirement-188
type helpJSONFlagGroup struct {
	Kind  string              `json:"kind"`
	Flags []string            `json:"flags"`
	When  []helpJSONCondition `json:"when,omitempty"`
}

// helpJSONFlagGroups copies groups into their inventory shape; nil when there
// are none so the key is omitted.
//
// DHF-REQ: keel/requirement-188
func helpJSONFlagGroups(groups []FlagGroup) []helpJSONFlagGroup {
	if len(groups) == 0 {
		return nil
	}
	out := make([]helpJSONFlagGroup, 0, len(groups))
	for _, g := range groups {
		out = append(out, helpJSONFlagGroup{
			Kind:  string(g.Kind),
			Flags: append([]string{}, g.Flags...),
			When:  helpJSONConditions(g.When),
		})
	}
	return out
}

// helpJSONFlags converts flag specs to their inventory shape. Aliases carries
// each short alias without its dash, and Enum the accepted value set.
func helpJSONFlags(specs []FlagSpec) []helpJSONFlag {
	flags := make([]helpJSONFlag, 0, len(specs))
	for _, f := range specs {
		var aliases []string
		if f.Alias != "" {
			aliases = []string{f.Alias}
		}
		flags = append(flags, helpJSONFlag{
			Name:          f.Name,
			Aliases:       aliases,
			Placeholder:   f.Placeholder,
			Enum:          append([]string(nil), f.Enum...),
			Default:       f.Default,
			Description:   f.Description,
			Required:      f.Required,
			RequiredWhen:  helpJSONConditions(f.RequiredWhen),
			ForbiddenWhen: helpJSONConditions(f.ForbiddenWhen),
		})
	}
	return flags
}

// helpJSONConditions copies conditions into their inventory shape; nil when
// there are none so the key is omitted.
//
// DHF-REQ: keel/requirement-186
func helpJSONConditions(conditions []FlagCondition) []helpJSONCondition {
	if len(conditions) == 0 {
		return nil
	}
	out := make([]helpJSONCondition, 0, len(conditions))
	for _, cond := range conditions {
		out = append(out, helpJSONCondition{Flag: cond.Flag, In: append([]string(nil), cond.In...), Present: cond.Present})
	}
	return out
}

// helpJSONCommand is the JSON element shape for one command in the structured
// help inventory. Flags is always a (possibly empty) array, never null.
type helpJSONCommand struct {
	Path         string              `json:"path"`
	Kind         string              `json:"kind"`
	HelpCategory string              `json:"help_category"`
	Summary      string              `json:"summary"`
	Usage        string              `json:"usage"`
	Invocable    *bool               `json:"invocable,omitempty"`
	Lines        []string            `json:"lines,omitempty"`
	Flags        []helpJSONFlag      `json:"flags"`
	FlagGroups   []helpJSONFlagGroup `json:"flag_groups,omitempty"`
	ExitCodes    []ExitCodeSpec      `json:"exit_codes,omitempty"`
}

// writeHelpJSON writes a single JSON array describing the program root, every
// command, and every help-only topic in the tree. Each element carries a kind
// so consumers can tell them apart: exactly one "root" element, one "command"
// element per command, and one "topic" element per help-only topic. The root
// element comes first. Its path is the program name, its usage is the root
// synopsis, its flags are the global flags (GlobalFlagSpecs plus
// Config.GlobalFlags, each with aliases and value set), and its invocable key
// states whether a bare invocation runs Config.RootHandler. Output is
// deterministic across calls.
//
// DHF-REQ: keel/requirement-100, keel/requirement-101
func (c *CommandSpec) writeHelpJSON(w io.Writer) error {
	c.inheritRootConfig()
	invocable := c.Config.RootHandler != nil
	commands := []helpJSONCommand{{
		Path:      c.program(),
		Kind:      "root",
		Summary:   c.Config.RootSummary,
		Usage:     strings.Join(c.rootSynopsisParts(), " "),
		Invocable: &invocable,
		Flags:     helpJSONFlags(mergeGlobalFlags(c.Config.GlobalFlags)),
	}}
	for _, child := range c.Subcommands {
		child.appendHelpJSON(&commands, []string{child.Name})
	}
	for _, topic := range helpOnlyTopics() {
		commands = append(commands, helpJSONCommand{
			Path:         topic.Name,
			Kind:         "topic",
			HelpCategory: "Topics",
			Summary:      topic.Summary,
			Usage:        c.program() + " help " + topic.Name,
			Lines:        topic.Lines(c.Config),
			Flags:        []helpJSONFlag{},
		})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(commands)
}

func (c *CommandSpec) appendHelpJSON(out *[]helpJSONCommand, path []string) {
	*out = append(*out, helpJSONCommand{
		Path:         strings.Join(path, " "),
		Kind:         "command",
		HelpCategory: commandHelpCategory(c),
		Summary:      c.Short,
		Usage:        strings.TrimPrefix(c.Usage(path), "usage: "),
		Flags:        helpJSONFlags(c.Flags),
		FlagGroups:   helpJSONFlagGroups(c.FlagGroups),
		ExitCodes:    append([]ExitCodeSpec{}, c.ExitCodes...),
	})
	for _, child := range c.Subcommands {
		childPath := append(append([]string{}, path...), child.Name)
		child.appendHelpJSON(out, childPath)
	}
}

// writeCommandHelp writes command help for one command node, including its
// summary, usage, declared flags, and nested subcommands.
func (c *CommandSpec) writeCommandHelp(w io.Writer, path []string) {
	c.renderCommandHelp(w, helpSection{}, path)
}

func (c *CommandSpec) renderCommandHelp(w io.Writer, section helpSection, path []string) {
	summary := c.Long
	if summary == "" {
		summary = c.Short
	}
	c.renderHelpHeader(w, section, c.helpTitle(path), summary, []string{strings.TrimPrefix(c.Usage(path), "usage: ")})
	if len(c.Flags) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flags:")
		printFlagRows(w, c.Flags, c.Config.helpWidth)
	}
	if len(c.FlagGroups) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Flag rules:")
		printFlagGroupRows(w, c.FlagGroups, c.Config.helpWidth)
	}
	if len(c.ExitCodes) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Exit codes:")
		printExitCodeRows(w, c.ExitCodes)
	}
	if len(c.Subcommands) == 0 {
		return
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Subcommands:")
	printCategorizedCommandRows(w, c.Subcommands, c.Config.helpWidth)
}

// printCategorizedCommandRows writes command summary rows under help-category
// headings. Category order and command order within each category follow
// declaration order. A list in which no command declares a help category
// resolves to the single synthesized default category and is written with no
// heading, because a heading there would name a partition the command tree
// never declared.
//
// DHF-REQ: keel/requirement-105
func printCategorizedCommandRows(w io.Writer, commands []*CommandSpec, helpWidth int) {
	categories := commandsByHelpCategory(commands)
	width := commandNameWidth(commands)
	if len(categories) == 1 && categories[0].defaulted {
		printIndentedCommandRows(w, categories[0].commands, 2, width, helpWidth)
		return
	}
	for _, category := range categories {
		fmt.Fprintf(w, "%s:\n", category.name)
		printIndentedCommandRows(w, category.commands, 2, width, helpWidth)
	}
}

func printIndentedCommandRows(w io.Writer, commands []*CommandSpec, indent, width, helpWidth int) {
	if width == 0 {
		width = commandNameWidth(commands)
	}
	prefix := strings.Repeat(" ", indent)
	hanging := strings.Repeat(" ", indent+width+2)
	for _, cmd := range commands {
		printWrapped(w, fmt.Sprintf("%s%-*s  ", prefix, width, cmd.Name), hanging, cmd.Short, helpWidth)
	}
}

func commandNameWidth(commands []*CommandSpec) int {
	width := 0
	for _, cmd := range commands {
		if len(cmd.Name) > width {
			width = len(cmd.Name)
		}
	}
	return width
}

// defaultHelpCategory is the help category synthesized for a command that
// declares none. It is stated once so the default and the heading-suppression
// rule in printCategorizedCommandRows cannot drift apart.
const defaultHelpCategory = "Other"

// helpCategoryRows is one heading's worth of command rows. defaulted records
// whether the name was synthesized rather than declared: it stays true only
// while every command in the category left HelpCategory empty, so a category a
// consumer deliberately names "Other" keeps its heading regardless of
// declaration order.
type helpCategoryRows struct {
	name      string
	defaulted bool
	commands  []*CommandSpec
}

func commandsByHelpCategory(commands []*CommandSpec) []helpCategoryRows {
	var categories []helpCategoryRows
	index := map[string]int{}
	for _, cmd := range commands {
		name := commandHelpCategory(cmd)
		at, ok := index[name]
		if !ok {
			index[name] = len(categories)
			categories = append(categories, helpCategoryRows{name: name, defaulted: true})
			at = len(categories) - 1
		}
		if cmd.HelpCategory != "" {
			categories[at].defaulted = false
		}
		categories[at].commands = append(categories[at].commands, cmd)
	}
	return categories
}

func commandHelpCategory(cmd *CommandSpec) string {
	if cmd.HelpCategory != "" {
		return cmd.HelpCategory
	}
	return defaultHelpCategory
}

func printFlagRows(w io.Writer, flags []FlagSpec, helpWidth int) {
	for _, f := range flags {
		value := ""
		if f.Placeholder != "" {
			value = " " + f.Placeholder
		}
		def := ""
		if f.Default != "" {
			def = " (default " + f.Default + ")"
		}
		alias := ""
		if f.Alias != "" {
			alias = "-" + f.Alias + ", "
		}
		fmt.Fprintf(w, "  %s--%s%s\n", alias, f.Name, value)
		printWrapped(w, "      ", "      ", f.Description+def+requirementSuffix(f)+forbiddenSuffix(f), helpWidth)
	}
}

// requirementSuffix is the help-row suffix that states a flag's requirement,
// placed after any default suffix: " (required)" for Required, and for
// RequiredWhen " (required when --b is x or y)", with further conditions
// appended as " or when --c is p". Empty when the flag is optional.
//
// DHF-REQ: keel/requirement-187, keel/requirement-188
func requirementSuffix(f FlagSpec) string {
	if f.Required {
		return " (required)"
	}
	if len(f.RequiredWhen) == 0 {
		return ""
	}
	return " (required when " + conditionsHelpText(f.RequiredWhen) + ")"
}

// forbiddenSuffix is the help-row suffix that states ForbiddenWhen, placed
// after requirementSuffix: " (not allowed when --b is x or y)". Empty when the
// flag declares no ForbiddenWhen.
//
// DHF-REQ: keel/requirement-189
func forbiddenSuffix(f FlagSpec) string {
	if len(f.ForbiddenWhen) == 0 {
		return ""
	}
	return " (not allowed when " + conditionsHelpText(f.ForbiddenWhen) + ")"
}

// conditionsHelpText renders conditions for help: "--b is x or y" for a value
// condition, "--b is supplied" for a presence condition, joined " or when ".
func conditionsHelpText(conditions []FlagCondition) string {
	parts := make([]string, 0, len(conditions))
	for _, cond := range conditions {
		if cond.Present {
			parts = append(parts, "--"+cond.Flag+" is supplied")
			continue
		}
		parts = append(parts, "--"+cond.Flag+" is "+strings.Join(cond.In, " or "))
	}
	return strings.Join(parts, " or when ")
}

// flagGroupPhrases is the help-line lead-in for each FlagGroupKind.
var flagGroupPhrases = map[FlagGroupKind]string{
	FlagGroupExactlyOne: "exactly one of ",
	FlagGroupAtLeastOne: "at least one of ",
	FlagGroupAtMostOne:  "at most one of ",
}

// printFlagGroupRows writes one "Flag rules:" line per group in declaration
// order: "  exactly one of --a | --b", with " (when --c is x)" appended for a
// conditioned group.
//
// DHF-REQ: keel/requirement-188
func printFlagGroupRows(w io.Writer, groups []FlagGroup, helpWidth int) {
	for _, g := range groups {
		line := flagGroupPhrases[g.Kind] + groupMemberList(g, " | ")
		if len(g.When) > 0 {
			line += " (when " + conditionsHelpText(g.When) + ")"
		}
		printWrapped(w, "  ", "    ", line, helpWidth)
	}
}

// printWrapped writes text as one or more lines. The first line starts with
// first and every continuation line with rest. When width is positive, words
// are packed greedily so no line exceeds width unless a single word is longer
// than the space left for it; zero or negative width writes one line. Existing
// line breaks in text are kept. Unwrapped output is byte-identical to the
// renderer before help wrapping existed.
//
// DHF-REQ: keel/requirement-166
func printWrapped(w io.Writer, first, rest, text string, width int) {
	if width <= 0 {
		fmt.Fprintf(w, "%s%s\n", first, text)
		return
	}
	prefix := first
	for _, para := range strings.Split(text, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			fmt.Fprintln(w, strings.TrimRight(prefix, " "))
			prefix = rest
			continue
		}
		line := prefix + words[0]
		for _, word := range words[1:] {
			if len(line)+1+len(word) > width {
				fmt.Fprintln(w, line)
				line = rest + word
				continue
			}
			line += " " + word
		}
		fmt.Fprintln(w, line)
		prefix = rest
	}
}

// printExitCodeRows writes aligned exit-code taxonomy rows in declaration order.
func printExitCodeRows(w io.Writer, codes []ExitCodeSpec) {
	width := 0
	for _, row := range codes {
		if n := len(fmt.Sprint(row.Code)); n > width {
			width = n
		}
	}
	for _, row := range codes {
		fmt.Fprintf(w, "  %-*d  %s\n", width, row.Code, row.Meaning)
	}
}

// subcommandAlternates returns a pipe-separated command-name list in command
// tree order for generated usage strings.
func subcommandAlternates(commands []*CommandSpec) string {
	names := make([]string, 0, len(commands))
	for _, child := range commands {
		names = append(names, child.Name)
	}
	return strings.Join(names, "|")
}

// simpleSpecs builds sorted leaf command specs from descriptions, using prefix
// plus each map key as the UsageSuffix text. It is a convenience for static topic lists
// whose commands only need generated help.
func simpleSpecs(prefix string, descriptions map[string]string) []*CommandSpec {
	keys := make([]string, 0, len(descriptions))
	for name := range descriptions {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	specs := make([]*CommandSpec, 0, len(keys))
	for _, name := range keys {
		specs = append(specs, &CommandSpec{Name: name, UsageSuffix: prefix + " " + name, Short: descriptions[name]})
	}
	return specs
}

// inheritRootConfig propagates the root program name to every descendant and fills
// missing child Config values from the root configuration, so child usage and
// help render with the same program name and root shell.
//
// Program is not one of the "missing" values: it is copied unconditionally, so
// one tree names one program at every depth and no node below the root can
// carry a different one.
//
// DHF-REQ: keel/requirement-152
func (c *CommandSpec) inheritRootConfig() {
	c.inheritConfig(c.Config)
}

func (c *CommandSpec) inheritConfig(cfg Config) {
	// Unconditional, not empty-only: a descendant's own Program is overwritten
	// by the root's. ValidateTree guarantees the root's value is non-empty.
	c.Config.Program = cfg.Program
	// Version travels the same path as Program so every command topic can
	// render the identity line requirement-111 puts on every help page.
	if c.Config.Version == "" {
		c.Config.Version = cfg.Version
	}
	// The help width travels with the root so every topic wraps to the
	// same width keel/cli measured once.
	if c.Config.helpWidth == 0 {
		c.Config.helpWidth = cfg.helpWidth
	}
	for _, child := range c.Subcommands {
		child.inheritConfig(c.Config)
	}
}

// program returns the one program token for this tree. It is a pure read of the
// inherited Config.Program and has no fallback: ValidateTree rejects an empty
// root value and inheritRootConfig copies the root's value to every descendant, so
// every call site — the help identity line, the generated usage line, and the
// subcommand-listing prefix strip — resolves the same token at every depth.
//
// DHF-REQ: keel/requirement-152
func (c *CommandSpec) program() string {
	return c.Config.Program
}

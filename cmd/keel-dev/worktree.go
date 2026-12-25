package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/david-aggeler/keel/cli"
	procexec "github.com/david-aggeler/keel/exec"
	logging "github.com/david-aggeler/keel/log"
	"github.com/david-aggeler/keel/worktree"
	"github.com/david-aggeler/keel/worktree/replicate"
	"gopkg.in/yaml.v3"
)

// worktreeCommandSpec is keel-dev's binding over keel/worktree: one namespace
// whose leaves cover bring-up (up, resume), tear-down (down), branch removal,
// and the two read-only reports (status, compare). The leaves carry argument
// parsing, keel/log-routed rendering, and the exit-code mapping and nothing
// else — every lifecycle decision belongs to keel/worktree.
//
// DHF-REQ: keel/requirement-114 (keel/ac-408, keel/ac-415)
func worktreeCommandSpec() *cli.CommandSpec {
	var upBase string
	var upReplicate string
	var downForce bool
	var branchDeleteForce bool
	var statusGlob string
	exitCodes := worktreeExitCodeSpecs()
	return &cli.CommandSpec{
		Name:      "worktree",
		Short:     "Bring worktrees up and down and report their state.",
		ExitCodes: exitCodes,
		Subcommands: []*cli.CommandSpec{
			{
				Name:         "up",
				UsageSuffix:  "worktree up [--base <ref>] <name>",
				Short:        "Create the worktree for a work item, or reuse the one already there.",
				HelpCategory: "Lifecycle",
				ExitCodes:    exitCodes,
				Positionals:  []cli.PositionalSpec{{Name: "name", Min: 1, Max: 1}},
				Flags: []cli.FlagSpec{
					{
						Name:         "base",
						Placeholder:  "ref",
						Description:  "Cut a newly created branch from this ref instead of the local default branch.",
						StringTarget: &upBase,
					},
					{
						Name:         "replicate",
						Placeholder:  "missing_only|refresh|off",
						Default:      string(worktree.ReplicatePolicyMissingOnly),
						Description:  "Control declared gitignored-item replication during bring-up.",
						Enum:         []string{string(worktree.ReplicatePolicyMissingOnly), string(worktree.ReplicatePolicyRefresh), string(worktree.ReplicatePolicyOff)},
						StringTarget: &upReplicate,
					},
				},
				Handler: handleWorktreeUp(&upBase, &upReplicate),
			},
			{
				Name:         "resume",
				UsageSuffix:  "worktree resume <name>",
				Short:        "Re-attach a worktree to a branch that already exists.",
				HelpCategory: "Lifecycle",
				ExitCodes:    exitCodes,
				Positionals:  []cli.PositionalSpec{{Name: "name", Min: 1, Max: 1}},
				Handler:      handleWorktreeResume,
			},
			{
				Name:         "down",
				UsageSuffix:  "worktree down [--force] <name>",
				Short:        "Remove a work item's worktree, keeping its branch.",
				HelpCategory: "Lifecycle",
				ExitCodes:    exitCodes,
				Positionals:  []cli.PositionalSpec{{Name: "name", Min: 1, Max: 1}},
				Flags: []cli.FlagSpec{{
					Name:        "force",
					Description: "Remove the checkout even though it still holds work.",
					BoolTarget:  &downForce,
				}},
				Handler: handleWorktreeDown(&downForce),
			},
			{
				Name:         "branch-delete",
				UsageSuffix:  "worktree branch-delete [--force] <name>",
				Short:        "Delete a work item's branch after its checkout is gone.",
				HelpCategory: "Lifecycle",
				ExitCodes:    exitCodes,
				Positionals:  []cli.PositionalSpec{{Name: "name", Min: 1, Max: 1}},
				Flags: []cli.FlagSpec{{
					Name:        "force",
					Description: "Delete the branch even when it is not merged.",
					BoolTarget:  &branchDeleteForce,
				}},
				Handler: handleWorktreeBranchDelete(&branchDeleteForce),
			},
			{
				Name:         "status",
				UsageSuffix:  "worktree status <name> | worktree status --glob <pattern>",
				Short:        "Report a work item's checkout, or every checkout matching a pattern.",
				HelpCategory: "Reports",
				ExitCodes:    exitCodes,
				Positionals:  []cli.PositionalSpec{{Name: "name", Min: 0, Max: 1}},
				Flags: []cli.FlagSpec{{
					Name:         "glob",
					Placeholder:  "pattern",
					Description:  "Report every registered checkout whose directory matches the pattern.",
					StringTarget: &statusGlob,
				}},
				Handler: handleWorktreeStatus(&statusGlob),
			},
			{
				Name:         "compare",
				UsageSuffix:  "worktree compare <name>",
				Short:        "Report a branch against its base ref, without rendering a verdict.",
				HelpCategory: "Reports",
				ExitCodes:    exitCodes,
				Positionals:  []cli.PositionalSpec{{Name: "name", Min: 1, Max: 1}},
				Handler:      handleWorktreeCompare,
			},
		},
	}
}

func worktreeExitCodeSpecs() []cli.ExitCodeSpec {
	docs := worktree.ExitCodeTaxonomy()
	specs := make([]cli.ExitCodeSpec, 0, len(docs))
	for _, doc := range docs {
		specs = append(specs, cli.ExitCodeSpec{Code: int(doc.Code), Meaning: doc.Meaning})
	}
	return specs
}

func handleWorktreeUp(base, replicatePolicy *string) cli.Handler {
	return func(ctx context.Context, args []string) error {
		if err := validateWorkItemName("up", args[0]); err != nil {
			return err
		}
		binding, err := newWorktreeBinding(ctx, strings.TrimSpace(*base))
		if err != nil {
			return err
		}
		return binding.up(ctx, args[0], worktree.ReplicatePolicy(strings.TrimSpace(*replicatePolicy)))
	}
}

func handleWorktreeResume(ctx context.Context, args []string) error {
	if err := validateWorkItemName("resume", args[0]); err != nil {
		return err
	}
	binding, err := newWorktreeBinding(ctx, "")
	if err != nil {
		return err
	}
	return binding.resume(ctx, args[0])
}

func handleWorktreeDown(force *bool) cli.Handler {
	return func(ctx context.Context, args []string) error {
		if err := validateWorkItemName("down", args[0]); err != nil {
			return err
		}
		binding, err := newWorktreeBinding(ctx, "")
		if err != nil {
			return err
		}
		return binding.down(ctx, args[0], *force)
	}
}

func handleWorktreeBranchDelete(force *bool) cli.Handler {
	return func(ctx context.Context, args []string) error {
		if err := validateWorkItemName("branch-delete", args[0]); err != nil {
			return err
		}
		binding, err := newWorktreeBinding(ctx, "")
		if err != nil {
			return err
		}
		return binding.branchDelete(ctx, args[0], *force)
	}
}

func handleWorktreeStatus(glob *string) cli.Handler {
	return func(ctx context.Context, args []string) error {
		pattern := strings.TrimSpace(*glob)
		switch {
		case pattern != "" && len(args) > 0:
			return worktreeInvalidArg("status", "keel-dev worktree status takes a name or --glob, not both")
		case pattern == "" && len(args) == 0:
			return worktreeInvalidArg("status", "keel-dev worktree status needs a name or --glob <pattern>")
		}
		if pattern == "" {
			if err := validateWorkItemName("status", args[0]); err != nil {
				return err
			}
		}
		binding, err := newWorktreeBinding(ctx, "")
		if err != nil {
			return err
		}
		if pattern != "" {
			return binding.statusGlob(ctx, pattern)
		}
		return binding.status(ctx, args[0])
	}
}

func handleWorktreeCompare(ctx context.Context, args []string) error {
	if err := validateWorkItemName("compare", args[0]); err != nil {
		return err
	}
	binding, err := newWorktreeBinding(ctx, "")
	if err != nil {
		return err
	}
	return binding.compare(ctx, args[0])
}

// dispatchKeelDev applies keel-dev's command-family exit-code taxonomy after
// shared CLI dispatch. Generic usage errors still exit 2; malformed worktree
// argv exits through the worktree invalid-argument row.
//
// DHF-REQ: keel/requirement-114 (keel/ac-414)
func dispatchKeelDev(ctx context.Context, tree *cli.CommandSpec, words []string) error {
	err := tree.Dispatch(ctx, words)
	if len(words) == 0 {
		return err
	}
	if words[0] == "gate" {
		return classifyGateArgvError(words, err)
	}
	if words[0] != "worktree" {
		return err
	}
	return classifyWorktreeArgvError(tree, words, err)
}

func classifyWorktreeArgvError(tree *cli.CommandSpec, words []string, err error) error {
	if err == nil {
		return nil
	}
	var usage *cli.UsageError
	if !errors.As(err, &usage) {
		return err
	}
	return worktreeInvalidArg("argv", worktreeArgvMessage(tree, words, usage.Error()))
}

func worktreeArgvMessage(tree *cli.CommandSpec, words []string, fallback string) string {
	namespace, ok := tree.Child("worktree")
	if !ok {
		return fallback
	}
	usage := namespace.Usage([]string{"worktree"})
	if len(words) == 1 {
		return fmt.Sprintf("missing worktree command\n%s", usage)
	}
	if _, ok := namespace.Child(words[1]); !ok {
		return fmt.Sprintf("unknown worktree command %q\n%s", words[1], usage)
	}
	return fallback
}

// worktreeBinding is one resolved worktree session: the manager, the primary
// checkout the worktrees hang off, and the two output streams — narrative
// through keel/log, the single result line on the protocol stream.
type worktreeBinding struct {
	manager      *worktree.Manager
	primary      string
	worktreesDir string
	// worktreesDirPresent records whether the worktrees parent existed at
	// resolution time. The reports name a path even when it does not.
	worktreesDirPresent bool
	logger              *slog.Logger
	out                 io.Writer
}

// worktreeBaseDefault is the repo-local worktrees parent used when no marker
// file declares an override.
const worktreeBaseDefault = "worktrees/"

// worktreeMarkerFile is the optional marker whose placeholders.worktree_base
// row relocates the worktrees parent.
const worktreeMarkerFile = "openbrain-client.local.yaml"

// openbrainClientConfigFile is the committed product-policy file whose keel:
// namespace carries worktree replication declarations.
const openbrainClientConfigFile = "openbrain-client.yaml"

// newWorktreeBinding resolves the primary checkout first, then the marker-based
// worktrees parent, so every worktree verb in this process addresses one shared
// path convention.
func newWorktreeBinding(ctx context.Context, baseRef string) (*worktreeBinding, error) {
	state := stateFrom(ctx)
	primary, err := primaryCheckout(ctx, state.logger, state.root)
	if err != nil {
		return nil, err
	}
	base, err := worktreeBase(primary)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(primary, base)
	present := false
	if info, statErr := os.Stat(dir); statErr == nil && info.IsDir() {
		present = true
		if resolved, resolveErr := filepath.EvalSymlinks(dir); resolveErr == nil {
			dir = resolved
		}
	}
	manager, err := worktree.New(worktree.Config{
		RepoRoot:     primary,
		WorktreesDir: dir,
		Base:         baseRef,
		Logger:       state.logger,
	})
	if err != nil {
		return nil, worktreeExit("new", err)
	}
	return &worktreeBinding{
		manager:             manager,
		primary:             primary,
		worktreesDir:        dir,
		worktreesDirPresent: present,
		logger:              state.logger,
		out:                 state.protocol,
	}, nil
}

// primaryCheckout resolves the repository's primary worktree from the common
// git directory, so a verb invoked inside a linked worktree still anchors on the
// checkout the worktrees hang off. Reading git's own layout is plumbing, not
// lifecycle work.
func primaryCheckout(ctx context.Context, logger *slog.Logger, dir string) (string, error) {
	out, code, err := gitProbe(ctx, logger, dir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || code != 0 {
		return "", worktreeFailure("resolve", worktree.CodeNotInRepository, "%s is not inside a git repository", dir)
	}
	common := strings.TrimSpace(out)
	if common == "" {
		return "", worktreeFailure("resolve", worktree.CodeNotInRepository, "git reported no common directory for %s", dir)
	}
	primary := filepath.Dir(filepath.Clean(common))
	if resolved, resolveErr := filepath.EvalSymlinks(primary); resolveErr == nil {
		primary = resolved
	}
	if info, statErr := os.Stat(primary); statErr != nil || !info.IsDir() {
		return "", worktreeFailure("resolve", worktree.CodeNotInRepository, "could not locate the primary worktree of %s", dir)
	}
	return primary, nil
}

// worktreeBase reads the worktrees parent from the marker file's
// placeholders.worktree_base row, falling back to the default. An absolute
// declaration is refused rather than silently anchoring outside the repository.
func worktreeBase(primary string) (string, error) {
	body, err := os.ReadFile(filepath.Join(primary, worktreeMarkerFile))
	base := worktreeBaseDefault
	if err == nil {
		if declared := markerWorktreeBase(string(body)); declared != "" {
			base = declared
		}
	}
	if filepath.IsAbs(base) {
		return "", worktreeFailure("resolve", worktree.CodeConflict, "worktree_base must be a relative path, not absolute: %s", base)
	}
	return base, nil
}

// markerWorktreeBase extracts placeholders.worktree_base from the marker file's
// body. The marker is read positionally rather than parsed as YAML: keel's core
// compile graph carries no external dependencies, and one nested scalar does not
// justify one.
func markerWorktreeBase(body string) string {
	inPlaceholders := false
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimRight(line, " \t")
		if trimmed == "placeholders:" {
			inPlaceholders = true
			continue
		}
		if line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") && !strings.HasPrefix(line, "#") {
			inPlaceholders = false
			continue
		}
		if !inPlaceholders {
			continue
		}
		indented := strings.TrimLeft(line, " \t")
		if len(indented) == len(line) || !strings.HasPrefix(indented, "worktree_base:") {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(indented, "worktree_base:"))
		if idx := strings.Index(value, "#"); idx >= 0 {
			value = strings.TrimSpace(value[:idx])
		}
		return strings.Trim(value, `"'`)
	}
	return ""
}

// up brings the work item's worktree up by delegating the lifecycle decision and
// declared replication to keel/worktree, then rendering the outcome it returns.
//
// DHF-REQ: keel/requirement-113, keel/requirement-114 (keel/ac-408, keel/ac-409, keel/ac-411, keel/ac-416)
// DHF-REQ: keel/requirement-157
func (b *worktreeBinding) up(ctx context.Context, name string, policy worktree.ReplicatePolicy) error {
	if _, _, err := b.manager.Resolve(name); err != nil {
		return worktreeExit("up", err)
	}
	if err := b.ensureWorktreesDir(); err != nil {
		return err
	}
	replicateItems, err := loadWorktreeReplicateItems(b.primary)
	if err != nil {
		return worktreeExit("up", err)
	}
	created, err := b.manager.Up(ctx, name, worktree.UpOptions{
		ReplicateItems:  replicateItems,
		ReplicatePolicy: policy,
	})
	if err != nil {
		return worktreeExit("up", err)
	}

	switch created.Outcome {
	case worktree.UpCreated:
		b.logger.Info("worktree created", "worktree", created.Path, "branch", created.Branch, "base", created.Base, "base_sha", created.BaseSHA, "outcome", string(created.Outcome))
		return b.emit("up", name, created.Path)
	case worktree.UpAttached:
		b.logger.Info("worktree attached", "worktree", created.Path, "branch", created.Branch, "outcome", string(created.Outcome))
		return b.emit("up", name, created.Path)
	case worktree.UpReused:
		b.logger.Info("worktree already exists; no-op", "worktree", created.Path, "branch", created.Branch, "outcome", string(created.Outcome))
		return b.emit("up-noop", name, created.Path)
	default:
		return worktreeFailure("up", worktree.CodeGit, "worktree up returned unknown outcome %q for %s", created.Outcome, name)
	}
}

type openbrainKeelConfig struct {
	// Worktree carries keel-owned worktree policy nested in openbrain-client's
	// committed product-policy file.
	Worktree openbrainWorktreeConfig `yaml:"worktree"`
}

type openbrainWorktreeConfig struct {
	// Replicate declares gitignored primary-checkout items to materialize during
	// worktree bring-up.
	Replicate *replicate.Config `yaml:"replicate"`
}

// loadWorktreeReplicateItems reads only openbrain-client.yaml's keel: subtree.
// The outer envelope belongs to openbrain-client, so unrelated top-level keys
// are ignored; once inside keel's namespace, KnownFields keeps the contract
// strict.
func loadWorktreeReplicateItems(root string) ([]worktree.ReplicateItem, error) {
	file := filepath.Join(root, openbrainClientConfigFile)
	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, worktreeFailure("up", worktree.CodeGit, "could not read %s: %v", file, err)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, worktreeFailure("up", worktree.CodeInvalidArgument, "decode %s: %v", file, err)
	}
	keelNode := yamlMappingValue(&doc, "keel")
	if keelNode == nil {
		return nil, nil
	}

	keelData, err := yaml.Marshal(keelNode)
	if err != nil {
		return nil, worktreeFailure("up", worktree.CodeInvalidArgument, "decode %s keel namespace: %v", file, err)
	}
	var cfg openbrainKeelConfig
	dec := yaml.NewDecoder(bytes.NewReader(keelData))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, worktreeFailure("up", worktree.CodeInvalidArgument, "decode %s keel namespace: %v", file, err)
	}
	if cfg.Worktree.Replicate == nil {
		return nil, nil
	}
	items, err := cfg.Worktree.Replicate.Resolve()
	if err != nil {
		return nil, worktreeFailure("up", worktree.CodeInvalidArgument, "resolve %s keel.worktree.replicate: %v", file, err)
	}
	return items, nil
}

func yamlMappingValue(doc *yaml.Node, key string) *yaml.Node {
	if doc == nil {
		return nil
	}
	node := doc
	if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		node = node.Content[0]
	}
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

// resume is the strict-alias compatibility verb for the attach outcome. It
// delegates to keel/worktree and then maps the returned outcome onto the legacy
// resume tokens.
//
// DHF-REQ: keel/requirement-113, keel/requirement-114 (keel/ac-409, keel/ac-411, keel/ac-420)
func (b *worktreeBinding) resume(ctx context.Context, name string) error {
	_, branch, err := b.manager.Resolve(name)
	if err != nil {
		return worktreeExit("resume", err)
	}
	// The strict-alias resume verb preserves the legacy branch-missing refusal
	// without letting the general bring-up path create that missing branch first.
	exists, err := b.manager.BranchExists(ctx, name)
	if err != nil {
		return worktreeExit("resume", err)
	}
	if !exists {
		return worktreeFailure("resume", worktree.CodeBranchMissing, "branch %s does not exist", branch)
	}
	if err := b.ensureWorktreesDir(); err != nil {
		return err
	}
	attached, err := b.manager.Up(ctx, name, worktree.UpOptions{})
	if err != nil {
		return worktreeExit("resume", err)
	}
	switch attached.Outcome {
	case worktree.UpAttached:
		b.logger.Info("worktree attached", "worktree", attached.Path, "branch", attached.Branch, "outcome", string(attached.Outcome))
		return b.emit("resume", name, attached.Path)
	case worktree.UpReused:
		b.logger.Info("worktree already registered; no-op", "worktree", attached.Path, "branch", attached.Branch, "outcome", string(attached.Outcome))
		return b.emit("resume-noop", name, attached.Path)
	default:
		b.logger.Info("worktree resume reached non-attach outcome", "worktree", attached.Path, "branch", attached.Branch, "outcome", string(attached.Outcome))
		return worktreeFailure("resume", worktree.CodeBranchMissing,
			"branch %s reached outcome %q, want %q", branch, attached.Outcome, worktree.UpAttached)
	}
}

// down removes the work item's checkout, keeping its branch. An already-absent
// checkout is a no-op success; a checkout still holding work, or one whose
// registration git cannot be trusted with, is refused with every offending item
// named.
//
// Commits absent from every remote are deliberately NOT blocking under this
// verb's selected policy: tear-down never deletes the branch, so the branch ref
// keeps them reachable.
//
// DHF-REQ: keel/requirement-114 (keel/ac-439)
func (b *worktreeBinding) down(ctx context.Context, name string, force bool) error {
	path, branch, err := b.manager.Resolve(name)
	if err != nil {
		return worktreeExit("down", err)
	}
	state, err := b.manager.State(ctx, name)
	if err != nil {
		return worktreeExit("down", err)
	}
	if !state.Exists && !state.Registered {
		b.logger.Info("worktree already gone; no-op", "worktree", path, "branch", branch)
		return b.emit("down-noop", name, path)
	}
	if !state.Exists {
		// The directory is gone but the registration survived; keel/worktree
		// prunes it. Nothing on disk is destroyed, so this stays a no-op to the
		// caller.
		if _, err := b.manager.Down(ctx, name, worktree.DownOptions{}); err != nil {
			b.reportBlockers(err)
			return worktreeExit("down", err)
		}
		b.logger.Info("stale worktree registration pruned", "worktree", path)
		return b.emit("down-noop", name, path)
	}

	removed, err := b.manager.Down(ctx, name, worktree.DownOptions{
		Policy: worktree.DownPolicyKeepBranchCommits,
		Force:  force,
	})
	if err != nil {
		b.reportBlockers(err)
		return worktreeExit("down", err)
	}
	b.logger.Info("worktree removed", "worktree", removed.Path, "branch", removed.Branch, "outcome", string(removed.Outcome))
	return b.emit("down", name, removed.Path)
}

// branchDelete removes the work item's branch as a leaf separate from
// tear-down. The default path delegates to keel/worktree's safe delete; --force
// delegates to the explicit force escape.
//
// DHF-REQ: keel/requirement-114 (keel/ac-415)
func (b *worktreeBinding) branchDelete(ctx context.Context, name string, force bool) error {
	_, branch, err := b.manager.Resolve(name)
	if err != nil {
		return worktreeExit("branch-delete", err)
	}
	if force {
		if err := b.manager.ForceDeleteBranch(ctx, name); err != nil {
			return worktreeExit("branch-delete", err)
		}
		b.logger.Info("worktree branch force-deleted", "branch", branch, "outcome", "deleted")
		return b.write(fmt.Sprintf("branch-delete %s", name))
	}
	if err := b.manager.DeleteBranch(ctx, name); err != nil {
		return worktreeExit("branch-delete", err)
	}
	b.logger.Info("worktree branch deleted", "branch", branch, "outcome", "deleted")
	return b.write(fmt.Sprintf("branch-delete %s", name))
}

// status reports one work item's checkout: the machine-readable line the skill
// scripts consume, plus the full inspection through keel/log.
//
// DHF-REQ: keel/requirement-113, keel/requirement-114 (keel/ac-407, keel/ac-409, keel/ac-420)
func (b *worktreeBinding) status(ctx context.Context, name string) error {
	state, err := b.manager.State(ctx, name)
	if err != nil {
		return worktreeExit("status", err)
	}
	_, branch, err := b.manager.Resolve(name)
	if err != nil {
		return worktreeExit("status", err)
	}
	exists, err := b.manager.BranchExists(ctx, name)
	if err != nil {
		return worktreeExit("status", err)
	}
	b.logger.Info("worktree state",
		"worktree", state.Path,
		"branch", branch,
		"exists", state.Exists,
		"registered", state.Registered,
		"detached", state.Detached,
		"locked", state.Locked,
		"base", state.Base,
		"base_sha", state.BaseSHA,
		"ahead", state.Ahead,
		"behind", state.Behind,
		"blockers", len(state.Blockers.Blockers),
	)
	for _, blocker := range state.Blockers.Blockers {
		b.logBlocker(blocker)
	}
	return b.emitStatus(name, b.reportPath(name, state.Path), exists, state.Registered, state.Base, state.BaseSHA)
}

// statusGlob reports every directory under the worktrees parent whose name
// matches the pattern. A missing parent is zero matches, not a failure.
//
// DHF-REQ: keel/requirement-113, keel/requirement-114 (keel/ac-420, keel/ac-436)
func (b *worktreeBinding) statusGlob(ctx context.Context, pattern string) error {
	if !validWorktreeGlob(pattern) {
		return worktreeFailure("status", worktree.CodeInvalidArgument, "invalid glob pattern %q", pattern)
	}
	if !b.worktreesDirPresent {
		b.logger.Info("no worktrees directory; no matches", "dir", b.worktreesDir)
		return nil
	}
	entries, err := os.ReadDir(b.worktreesDir)
	if err != nil {
		return worktreeFailure("status", worktree.CodeBranchMissing, "could not read %s: %v", b.worktreesDir, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if matched, matchErr := filepath.Match(pattern, entry.Name()); matchErr != nil || !matched {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		path := filepath.Join(b.worktreesDir, name)
		exists, err := b.manager.BranchExists(ctx, name)
		if err != nil {
			if worktree.CodeOf(err) == worktree.CodeInvalidArgument {
				b.logger.Error("worktree glob entry could not be resolved",
					"worktree", path,
					"name", name,
					"err", err,
				)
				continue
			}
			return worktreeExit("status", err)
		}
		registered, err := b.registered(ctx, name)
		if err != nil {
			return worktreeExit("status", err)
		}
		state, err := b.manager.State(ctx, name)
		if err != nil {
			return worktreeExit("status", err)
		}
		if err := b.emitStatus(name, path, exists, registered, state.Base, state.BaseSHA); err != nil {
			return err
		}
	}
	return nil
}

// compare reports the branch against its base ref. It renders the git facts and
// every applicable reason, and deliberately no verdict — merge readiness is the
// caller's conjunction, not this verb's.
//
// DHF-REQ: keel/requirement-113, keel/requirement-114 (keel/ac-407, keel/ac-408)
func (b *worktreeBinding) compare(ctx context.Context, name string) error {
	comparison, err := b.manager.Compare(ctx, name)
	if err != nil {
		return worktreeExit("compare", err)
	}
	for _, reason := range comparison.Reasons {
		b.logger.Info("branch comparison finding", "kind", string(reason.Kind), "detail", reason.Detail)
	}
	b.logger.Info("branch comparison",
		"branch", comparison.Branch,
		"base", comparison.Base,
		"base_sha", comparison.BaseSHA,
		"ahead", comparison.Ahead,
		"behind", comparison.Behind,
		"reasons", len(comparison.Reasons),
	)
	return b.write(fmt.Sprintf("compare %s %s base=%s base_sha=%s ahead=%d behind=%d reasons=%d",
		name, comparison.Branch, comparison.Base, comparison.BaseSHA, comparison.Ahead, comparison.Behind, len(comparison.Reasons)))
}

// reportPath returns the path the reports name. The manager's path is used
// whenever the worktrees parent exists; when it does not, no managed child can
// be present there, so the report keeps the stable absent-checkout spelling
// beside the primary checkout.
func (b *worktreeBinding) reportPath(name, managed string) string {
	if b.worktreesDirPresent {
		return managed
	}
	return filepath.Join(filepath.Dir(b.primary), name)
}

// registered reports whether this repository lists a worktree for the work item.
func (b *worktreeBinding) registered(ctx context.Context, name string) (bool, error) {
	state, err := b.manager.State(ctx, name)
	if err != nil {
		return false, err
	}
	return state.Registered, nil
}

// ensureWorktreesDir creates the worktrees parent so bring-up lands under it
// even on a checkout that has never had one.
func (b *worktreeBinding) ensureWorktreesDir() error {
	if err := os.MkdirAll(b.worktreesDir, 0o755); err != nil {
		return worktreeFailure("up", worktree.CodeGit, "could not create %s: %v", b.worktreesDir, err)
	}
	b.worktreesDirPresent = true
	return nil
}

// gitProbe runs one read-only git command through keel/exec and returns its
// stdout and exit status. A non-zero status is an answer, not an error, so the
// caller decides what it means — and keel/exec records it at Debug, not Error.
//
// DHF-REQ: keel/requirement-24
// DHF-REQ: keel/requirement-205 (keel/ac-940)
func gitProbe(ctx context.Context, logger *slog.Logger, dir string, args ...string) (string, int, error) {
	stdout := procexec.NewCapture(procexec.DefaultCaptureBytes)
	request := procexec.Request{Stdout: stdout, Stderr: io.Discard, Program: "git", Args: args, Dir: dir, FailureLevel: slog.LevelDebug}
	if logger != nil {
		request.Logger = logger
	}
	process, err := procexec.Start(ctx, request)
	if err != nil {
		return "", -1, worktreeFailure("probe", worktree.CodeGit, "could not start git %s: %v", strings.Join(args, " "), err)
	}
	result, waitErr := process.Wait()
	if errors.Is(waitErr, procexec.ErrOutputLimitExceeded) {
		return stdout.String(), result.ExitCode, waitErr
	}
	return stdout.String(), result.ExitCode, nil
}

// worktreeWorkItemKinds is keel's own work-item taxonomy. It lives here, in
// keel's development CLI, and deliberately NOT in keel/worktree: that package is
// consumer-agnostic (keel/ac-399), and a package that knows what a "cr" or an
// "epic" is has stopped being neutral. keel-dev may know keel's vocabulary.
var worktreeWorkItemKinds = []string{"cr", "epic", "story"}

// worktreeSlugMaxLen bounds operator-facing names so generated paths and result
// tokens stay readable.
const worktreeSlugMaxLen = 100

// validateWorkItemName decides whether a name is a well-formed work item —
// <kind>-<seq> with an optional -<slug> — and is the ONE implementation of that
// judgement in keel-dev. The worktree package stays consumer-neutral, while
// invalid worktree argv is refused with the in-family invalid-argument status.
//
// The checks run in deterministic order — kind, slug charset, slug length, seq
// — so a name wrong in more than one way gets a stable primary diagnostic.
//
// The slug is optional because the autonomous run-queue tail owns worktrees
// named cr-<seq> with no slug (CLAUDE.md).
//
// DHF-REQ: keel/requirement-113, keel/requirement-114 (keel/ac-399, keel/ac-414, keel/ac-437)
func validateWorkItemName(op, name string) error {
	parts := strings.SplitN(name, "-", 3)
	if !worktreeWorkItemKind(parts[0]) {
		return worktreeInvalidArg(op, fmt.Sprintf("invalid kind %q in work-item name %q: want one of %s",
			parts[0], name, strings.Join(worktreeWorkItemKinds, ", ")))
	}
	if len(parts) > 2 {
		slug := parts[2]
		if !validWorktreeSlug(slug) {
			return worktreeInvalidArg(op, fmt.Sprintf("invalid slug %q in work-item name %q: want a lowercase letter or digit, then lowercase letters, digits, and dashes",
				slug, name))
		}
		if len(slug) > worktreeSlugMaxLen {
			return worktreeInvalidArg(op, fmt.Sprintf("slug too long in work-item name %q: %d characters, want at most %d",
				name, len(slug), worktreeSlugMaxLen))
		}
	}
	seq := ""
	if len(parts) > 1 {
		seq = parts[1]
	}
	if !validWorktreeSeq(seq) {
		return worktreeInvalidArg(op, fmt.Sprintf("invalid seq %q in work-item name %q: want one or more digits", seq, name))
	}
	return nil
}

func worktreeWorkItemKind(kind string) bool {
	for _, known := range worktreeWorkItemKinds {
		if kind == known {
			return true
		}
	}
	return false
}

// validWorktreeSlug keeps slugs lowercase and path-token friendly:
// ^[a-z0-9][a-z0-9-]*$.
func validWorktreeSlug(slug string) bool {
	if slug == "" {
		return false
	}
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// validWorktreeSeq requires the sequence segment to be decimal digits only:
// ^[0-9]+$.
func validWorktreeSeq(seq string) bool {
	if seq == "" {
		return false
	}
	for i := 0; i < len(seq); i++ {
		if seq[i] < '0' || seq[i] > '9' {
			return false
		}
	}
	return true
}

// validWorktreeGlob allows one basename pattern with simple work-item
// characters and '*'. It excludes path separators, dot expressions, whitespace,
// and character classes before the pattern reaches filepath.Match.
func validWorktreeGlob(pattern string) bool {
	if pattern == "" {
		return false
	}
	first := pattern[0]
	if first < 'a' || first > 'z' {
		return false
	}
	for _, r := range pattern {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '*', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// emit writes one "<token> <name> <path>" result line.
func (b *worktreeBinding) emit(token, name, path string) error {
	return b.write(fmt.Sprintf("%s %s %s", token, name, path))
}

// emitStatus writes one status result line.
func (b *worktreeBinding) emitStatus(name, path string, branch, registered bool, base, baseSHA string) error {
	line := fmt.Sprintf("status %s %s branch=%t worktree=%t", name, path, branch, registered)
	if base != "" || baseSHA != "" {
		line += fmt.Sprintf(" base=%s base_sha=%s", base, baseSHA)
	}
	return b.write(line)
}

// write puts one result line on the protocol stream. Result lines are the
// machine-readable contract operators and skills consume; the narrative around
// them goes through keel/log.
func (b *worktreeBinding) write(line string) error {
	if b.out == nil {
		return nil
	}
	_, err := io.WriteString(b.out, line+"\n")
	return err
}

// logBlocker records one blocking item with its remediation, so the operator
// reads what stands in the way and what would clear it.
func (b *worktreeBinding) logBlocker(blocker worktree.Blocker) {
	b.logger.Error("worktree blocker",
		"kind", string(blocker.Kind),
		"path", blocker.Path,
		"commit", blocker.Commit,
		"detail", blocker.Detail,
		"remediation", blocker.Remediation,
	)
}

// reportBlockers surfaces the inspection carried by a keel/worktree refusal, if
// it carries one.
func (b *worktreeBinding) reportBlockers(err error) {
	var typed *worktree.Error
	if !errors.As(err, &typed) || typed.Blockers == nil {
		return
	}
	for _, blocker := range typed.Blockers.Blockers {
		b.logBlocker(blocker)
	}
}

// worktreeFailure builds a refusal carrying the taxonomy's exit status.
func worktreeFailure(op string, code worktree.ErrorCode, format string, args ...any) error {
	return &logging.OperationalError{
		Op:         "worktree " + op,
		Detail:     fmt.Sprintf(format, args...),
		ExitStatus: int(code),
	}
}

func worktreeInvalidArg(op, message string) error {
	return worktreeExit(op, &worktree.Error{Op: op, Code: worktree.CodeInvalidArgument, Message: message})
}

// worktreeExit maps a keel/worktree failure onto its exit status. A failure the
// package does not classify exits 1, the taxonomy's git-error status.
func worktreeExit(op string, err error) error {
	if err == nil {
		return nil
	}
	code := worktree.CodeOf(err)
	if code == 0 {
		code = worktree.CodeGit
	}
	e := logging.NewOperationalError("", err)
	e.Op = "worktree " + op
	e.ExitStatus = int(code)
	return e
}

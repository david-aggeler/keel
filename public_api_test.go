package keel_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// DHF-TEST: keel/requirement-33
// DHF-TEST: keel/ac-1078, keel/ac-1079, keel/ac-1080, keel/ac-1081, keel/ac-1083, keel/ac-1084, keel/ac-1086, keel/ac-1087
func TestTargetPublicAPI(t *testing.T) {
	contracts := map[string]struct{ present, absent string }{
		"cli":                {"CommandSpec.UsageSuffix Config.ErrorUsage Config.CommandHelpUsage FlagSpec.Description FlagSpec.Placeholder", "SimpleSpecs SubcommandAlternates ModeHelpLines CommandSpec.InheritConfig CommandSpec.Use Config.Usage Config.CommandUsage FlagSpec.Short FlagSpec.Value"},
		"exec":               {"Logger ErrAuthFailed DefaultPreflightTimeout PreflightRequest.Timeout PreflightResult.ModelListed PreflightResult.CatalogSize AuthStateOK AuthStateFailed AuthStateUnknown LimitWindow.Scope PreflightError.Reason PreflightError.CLIVersion PreflightError.Duration LimitReachedError.Windows PreflightFailureReasonTimeout PreflightFailureReasonExit PreflightFailureReasonDecode PreflightFailureReasonUnknownShape PreflightFailureReasonAuthUnknown ErrModelNotListed ErrPreflightFailed KillReason KillReasonWriterError KillReasonOutputLimit KillReasonContextCancel ResultOf DefaultCaptureBytes Start DefaultFailureTailLines ErrLimitReached LimitState.ReportedReached LineClass.DeclaredLevel Env.InheritProfiles EnvProfile EnvProfileBase EnvProfileGo EnvProfileGit EnvProfileDocker EnvProfilePNPM", "processLogger FactsOf DefaultMaxOutputBytes ProcessStart FailureTailLines ErrQuotaExhausted LimitState.ReachedReported LineClass.Declared Env.InheritFor Profile ProfileBase ProfileGo ProfileGit ProfileDocker ProfilePNPM"},
		"exec/agent":         {"Agent Preflighter NewClaude NewCodex NewAgy Config.Bin Config.Logger Request.Prompt Request.Permission Request.Timeout Request.MaxTurns Request.AllowedTools Request.Resume Request.JSONSchema Request.OnEvent Request.AllowInconclusivePreflight Result.Text Result.SessionID Result.Process Result.Usage Result.CostUSD Result.Preflight Result.Limit Result.Denials Result.StructuredOutput Result.Events Result.Native Usage.Input Usage.Output Usage.CacheRead Usage.CacheCreation Usage.Reasoning Event.Type Event.Raw Denial.Tool Denial.Raw Capability Capabilities Capabilities.Has Capabilities.List Permission PermissionAuto PermissionBypass ErrUnsupported CapabilityTurnLimit CapabilityCostReport CapabilityLimitTelemetry CapabilityQuotaPreflight CapabilityAuthPreflight CapabilityDenialReport CapabilityToolAllowList CapabilityResume CapabilityStructuredOutput CapabilityGracefulCancel CapabilityMultiTurn CapabilityInferenceProbe InferenceProber InferenceProber.ProbeInference InferenceProbeResult InferenceProbeResult.Text InferenceProbeResult.Usage InferenceProbeResult.CostUSD InferenceProbeResult.Preflight InferenceProbeResult.Duration InferenceProbeTimeout cliAgent.ProbeInference", "Request.SkipPermissions Request.Bin Request.Sandbox"},
		"exec/agy":           {"Run Preflight Version NewEnv VerifiedVersion Request.StartAttrs Mode ModeAuto ModeAcceptEdits ModeBypass ErrModeNotVerified Status StatusSuccess Request.Mode Request.Timeout Request.AllowedTools Request.AllowInconclusivePreflight Request.OutputBudgetBytes Result.Preflight Result.Status Result.FinishedReason Result.ConversationID Result.Denials Result.CLIError Result.Final Denial.Action Denial.DisplayName CLIError.Status CLIError.Retryable StartSession Session ErrSessionClosed SessionRequest.Mode SessionRequest.AllowInconclusivePreflight SessionRequest.OutputBudgetBytes TurnResult.Status TurnResult.FinishedReason TurnResult.Text TurnResult.StructuredOutput TurnResult.Usage TurnResult.UsageDelta TurnResult.TurnsDelta TurnResult.DurationDelta TurnResult.NewDenials TurnResult.SessionEnded SessionResult.Process SessionResult.UnexpectedResult", "ModePlan Request.SkipPermissions Request.Conversation Request.Resume Request.MaxOutputBytes Result.ExitCode Result.Limit SessionRequest.ConversationID SessionRequest.Prompt SessionRequest.Timeout TurnResult.ExitCode TurnResult.Process"},
		"exec/claude":        {"Preflight VerifiedVersion Request.StartAttrs Request.OnEvent Request.AllowInconclusivePreflight Result.Preflight Result.ReportedDuration Result.Turns Request.OutputBudgetBytes", "Result.ExitCode Result.DurationMS Result.NumTurns Result.Raw Request.MaxOutputBytes"},
		"exec/codex":         {"Preflight VerifiedVersion Request.StartAttrs Request.AllowInconclusivePreflight Result.Preflight Result.RawStdout Result.LastEvent Result.Denials Denial.Command Denial.Output Denial.Raw SandboxDeniedText Request.OutputBudgetBytes", "Result.ExitCode Result.Raw Result.Final Request.MaxOutputBytes"},
		"lock":               {"ModeExclusive ModeShared WaitTimeoutError.Name FormatToken", "Exclusive Shared WaitTimeoutError.Lock RenderToken"},
		"log":                {"ConsoleHuman ConsoleAI Config.Color Config.ConsoleLevel Config.FileLevel Config.ConsoleWriter Config.ConsoleWarnWriter Config.PerRunJSONL ParseLevel FormatLevel Logger.Metric OperationalError.Detail Logger.RegisterSecretURL Logger.StartupBanner Logger.BuildIdentity", "RedactString RedactErr ConsolePlain ConsoleSparseAI Config.ForceColor Config.DisableColor Config.ConsoleVerbosity Config.FileVerbosity Config.Writer Config.WarnWriter Config.PerRun LevelFromString LevelToString Logger.Emit OperationalError.Message Logger.RegisterURL Logger.JSONLLogPath Logger.Event Logger.LogBuildIdentity"},
		"log/logtest":        {"Capture.Records Capture.LastRecord", "Capture.AllJSON Capture.LastJSON"},
		"log/otel":           {"Config.Service", "Config.ServiceName"},
		"log/recent":         {"LevelPolicy.MaxEntries", "LevelPolicy.Cap"},
		"log/retention":      {"Totals.PlainCount Totals.CompressedCount", "Totals.PlainFiles Totals.CompressedFiles SetReport.Deleted SetReport.Compressed"},
		"redact":             {"Builder.AddSecretURL Builder.AddBasicAuth Finding.MatchedRules", "Builder.AddURL Builder.AddBasic Finding.Rules"},
		"redact/redacttest":  {"WriteVariants", "Emit"},
		"term":               {"DefaultSize TerminalSize", "FileSize"},
		"testbridge":         {"Runtime.Logger NewCommandSpec StateClearer ExclusiveGroupResetter ExclusiveGroupResetRequest DesiredStateReconcileRequest LaneEntry RunError.ExitCode", "Runtime.Log TestTreeProvider MaintenanceItemProvider CommandSpec ClearStateProvider ExclusiveResetProvider ExclusiveResetRequest DesiredStateRowRunRequest LaneFileLane"},
		"vscode":             {"RunEventKind RunEventSource FindingSeverity ConditionKind DesiredStateStatus DesiredStateAction ReconcileState TestItemKind SchemaFS RequestedItem DesiredStateRow GoElapsedMS VitestDurationMS VitestFileDurationMS GoOutputBelongsToSelection GoResultBelongsToSelection MergeStatusEvent IsRunEvent IsRunEventSource Finding.IsError LatestLaneRuns RunEngine NewRunEngine WorkspaceProfile.RepoRoot RunEventSink TestItemID EmitRunError PlaywrightProgressObserver.WrapSink", "StringInSlice FloatDurationMillis InitTestBridgeConfig UpgradeTestBridgeConfig ConfigUpgradeResult NormalizePlaywrightReportPath PlaywrightProgressObserver.Project SchemasFS RunRequest DesiredState GoElapsedMillis VitestDurationMillis VitestFileDurationMillis OutputBelongsToGoSelection GoJSONResultBelongsToSelection MergedStatusEvent IsKnownRunEvent IsKnownRunEventSource IsErrorSeverity LatestRunsForIDs Engine NewEngine WorkspaceProfile.Repo RunEventWriter TSItemID EmitErroredForTestIDs PlaywrightProgressObserver.FinalEventTrackingWriter"},
		"worktree":           {"UpOutcome UpCreated UpAttached UpReused UpOptions.ReplicateItems UpOptions.ReplicatePolicy ReplicateModeCopy ReplicateModeLink ReplicatePolicyMissingOnly ReplicatePolicyRefresh ReplicatePolicyOff BlockerReport State.Blockers Error.Blockers ExitCodeSpec Manager.ResetToBase", "Logger Outcome OutcomeCreated OutcomeAttached OutcomeReused UpOptions.Replicate UpOptions.Policy ReplicateCopy ReplicateLink ReplicateMissingOnly ReplicateRefresh ReplicateOff StaleReport State.Stale Error.Report ExitCodeDoc Manager.ResetFresh"},
		"worktree/replicate": {"Entry", "CustomEntry"},
	}
	for dir, contract := range contracts {
		t.Run(dir, func(t *testing.T) {
			surface := packageSurface(t, dir)
			for _, name := range strings.Fields(contract.present) {
				if !surface[name] {
					t.Errorf("missing %s", name)
				}
			}
			for _, name := range strings.Fields(contract.absent) {
				if surface[name] {
					t.Errorf("retired %s remains", name)
				}
			}
		})
	}
}

// packageSurface returns the declared identifiers of the non-test files of
// dir: package-level names, Type.Method, Type.Field and Interface.Method.
func packageSurface(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("package files: %v", err)
	}
	surface := map[string]bool{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				name := d.Name.Name
				if d.Recv != nil {
					r := d.Recv.List[0].Type
					if p, ok := r.(*ast.StarExpr); ok {
						r = p.X
					}
					if p, ok := r.(*ast.IndexExpr); ok {
						r = p.X
					}
					if p, ok := r.(*ast.IndexListExpr); ok {
						r = p.X
					}
					name = r.(*ast.Ident).Name + "." + name
				}
				surface[name] = true
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						surface[s.Name.Name] = true
						if st, ok := s.Type.(*ast.StructType); ok {
							for _, field := range st.Fields.List {
								for _, name := range field.Names {
									surface[s.Name.Name+"."+name.Name] = true
								}
							}
						}
						if iface, ok := s.Type.(*ast.InterfaceType); ok {
							for _, method := range iface.Methods.List {
								for _, name := range method.Names {
									surface[s.Name.Name+"."+name.Name] = true
								}
							}
						}
					case *ast.ValueSpec:
						for _, name := range s.Names {
							surface[name.Name] = true
						}
					}
				}
			}
		}
	}
	return surface
}

// TestOneProbeEntryPoint: the only exported identifiers that contain Probe in
// the agent packages are the InferenceProber surface of exec/agent, and its
// one model-calling member is the ProbeInference method of the agent type;
// exec/claude, exec/codex and exec/agy export no probe identifier.
//
// DHF-TEST: keel/requirement-236 (keel/ac-1145)
func TestOneProbeEntryPoint(t *testing.T) {
	allowed := map[string]string{
		"exec/agent":  "CapabilityInferenceProbe InferenceProber InferenceProber.ProbeInference InferenceProbeResult InferenceProbeResult.Text InferenceProbeResult.Usage InferenceProbeResult.CostUSD InferenceProbeResult.Preflight InferenceProbeResult.Duration InferenceProbeTimeout cliAgent.ProbeInference",
		"exec/claude": "",
		"exec/codex":  "",
		"exec/agy":    "",
	}
	for dir, list := range allowed {
		t.Run(dir, func(t *testing.T) {
			want := map[string]bool{}
			for _, name := range strings.Fields(list) {
				want[name] = true
			}
			for name := range packageSurface(t, dir) {
				last := name[strings.LastIndex(name, ".")+1:]
				if !strings.Contains(name, "Probe") || !ast.IsExported(last) {
					continue
				}
				if !want[name] {
					t.Errorf("%s exports %s: no second probe entry point (keel/requirement-236)", dir, name)
				}
				delete(want, name)
			}
			for name := range want {
				t.Errorf("%s lacks %s", dir, name)
			}
		})
	}
}

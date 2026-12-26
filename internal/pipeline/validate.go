package pipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/aiulian25/composewright/internal/composefile"
	"github.com/aiulian25/composewright/internal/ir"
	"github.com/aiulian25/composewright/internal/llm"
	"github.com/aiulian25/composewright/internal/policy"
	"github.com/aiulian25/composewright/internal/redact"
	"github.com/aiulian25/composewright/internal/rules"
	"github.com/aiulian25/composewright/internal/sandbox"
	"github.com/aiulian25/composewright/internal/store"
	"github.com/aiulian25/composewright/internal/workspace"
)

// ErrBlocked means the policy gate blocks the plan, so it must not run.
var ErrBlocked = errors.New("the policy gate blocks this plan; resolve its findings first")

const (
	logsDirName = "logs"
	// unresolvedRule and unresolvedMessage refuse a compose.yaml that
	// Compose cannot resolve with its .env.
	unresolvedRule    = "P13"
	unresolvedMessage = "compose.yaml does not resolve with its .env, so it cannot run: %s"
	logFileMode       = 0o600
	logDirMode        = 0o700
	startHeader       = "== docker compose up\n"
	logsHeader        = "\n== docker compose logs\n"
	statusLinePrefix  = "Validation: "
	// notValidated is the status of a version no run has tested.
	notValidated = "not validated yet"
	// changedFromNote names the tested version an untested one was made from.
	changedFromNote = "; v%d, which this version was changed from, was %s"
	// handEditedNote heads DEPLOY.md of a version whose compose.yaml a person
	// edited: the steps follow the plan, which the edit may have outgrown.
	handEditedNote = "Edited by hand: compose.yaml was changed after it was generated, and the steps below follow the plan it came from; check them against it."
	minimumSecret  = 4
	// draftsRemovedKey counts, in a passing run's audit entry, the untested
	// versions before it that the pass removed.
	draftsRemovedKey = "drafts_removed"
)

// Repairer proposes a corrected plan after a failed run; llm.Assistant is
// the real one. Without one, a failure is left for a human.
type Repairer interface {
	Repair(ctx context.Context, plan *ir.IR, verdict sandbox.Verdict) (*ir.IR, llm.Call, error)
}

// Approval shows the plan and returns whether it may run. Nothing runs
// before it returns true.
type Approval func(result *Result) (bool, error)

// validationLoop runs the stack, repairs and re-runs up to the configured
// number of iterations counted from first, and records every verdict and
// its logs.
func validationLoop(ctx context.Context, dependencies Dependencies, options Options, result *Result, first int) error {
	observer := dependencies.Observer
	runner := dependencies.Sandbox
	if runner == nil {
		return errors.New("validation needs the docker CLI; pass --no-validate to skip it")
	}
	if err := runner.RequireCompose(ctx); err != nil {
		return err
	}
	if removed, err := runner.Janitor(ctx); err != nil || len(removed) > 0 {
		result.Notices = append(result.Notices, janitorNotice(removed, err))
	}
	limit := max(options.MaxIterations, 1)
	for iteration := first; ; iteration++ {
		leaveSandbox, err := dependencies.enter(ctx, ClassSandbox, StepValidate)
		if err != nil {
			return observer.failed(StepValidate, err)
		}
		observer.step(StepValidate, StateRunning, fmt.Sprintf("run %d of at most %d", iteration, limit))
		input := sandboxInput(result.Plan, result.Files, result.Values, iteration, options.BenignLogPatterns)
		input.Live = observer.Line
		verdict, err := runner.Validate(ctx, input)
		leaveSandbox()
		if err != nil {
			return observer.failed(StepValidate, err)
		}
		result.Verdicts = append(result.Verdicts, verdict)
		status := statusAfter(verdict, dependencies.Repairer != nil && iteration < limit)
		if err := record(ctx, dependencies.Workspace, result.Project, result.Generation, verdict, status); err != nil {
			return observer.failed(StepValidate, err)
		}
		verdictState := StateDone
		if !verdict.Passed() {
			verdictState = StateFailed
		}
		observer.step(StepValidate, verdictState, describe(verdict))
		if status != store.StatusFailed {
			return nil
		}
		observer.step(StepRepair, StateRunning, fmt.Sprintf("asking the model to repair run %d", iteration))
		if err := repair(ctx, dependencies, options, result, verdict, iteration+1); err != nil {
			result.Notices = append(result.Notices, "repair stopped: "+err.Error())
			observer.step(StepRepair, StateFailed, err.Error())
			return dependencies.Workspace.Store.SetProjectStatus(ctx, result.Project.ID, result.Generation.ID, store.StatusNeedsHuman)
		}
		observer.step(StepRepair, StateDone, "")
	}
}

// ApproveAndValidate runs a stored project's latest generation in the
// sandbox and repairs it up to the configured number of runs: what the web
// UI does once a person approves the Review page. The approval is audited
// with how it was given. A blocked plan is refused.
func ApproveAndValidate(ctx context.Context, dependencies Dependencies, name, via string) (*Result, error) {
	stored, err := Load(ctx, dependencies.Workspace, name)
	if err != nil {
		return nil, err
	}
	report, err := regate(ctx, dependencies, stored)
	if err != nil {
		return nil, err
	}
	if report.Blocked() {
		return nil, blockedError(name, report)
	}
	result, err := stored.result()
	if err != nil {
		return nil, err
	}
	result.Report = report
	options := stored.Options
	options.MaxIterations = dependencies.Config.Docker.Validate.MaxIterations
	details := map[string]any{"generation": stored.Generation.ID, "via": via, "allow_needs": options.AllowNeeds}
	if err := dependencies.Workspace.Store.Audit(ctx, dependencies.Workspace.Actor, store.ActionApprove, stored.Project.ID, details); err != nil {
		return nil, err
	}
	return result, validationLoop(ctx, dependencies, options, result, 1)
}

// regate runs both policy gates again on a stored version with today's
// configuration: its stored report reflects the allowlist and the profile
// as they were when it was made.
func regate(ctx context.Context, dependencies Dependencies, stored *Stored) (policy.Report, error) {
	project, err := composefile.Load(ctx, composeFileName, []byte(stored.Generation.ComposeYAML), nil, false)
	if err != nil {
		return policy.Report{}, fmt.Errorf("%w: %w", ErrComposeInvalid, err)
	}
	profile, err := loadProfile(dependencies.Config.Profile, stored.Options.ProfileFile)
	if err != nil {
		return policy.Report{}, err
	}
	input := policyInput(ctx, dependencies, stored.Plan, stored.source(), stored.Options)
	_, input.Images = stored.verifiedImages()
	input.Profile = profile
	env, err := stored.EnvFile(Revealed)
	if err != nil {
		return policy.Report{}, err
	}
	compose := []byte(stored.Generation.ComposeYAML)
	return policy.Evaluate(input).Merge(gateYAML(ctx, project, compose, env, secretValues(stored.Plan, stored.Values), input)), nil
}

// blockedError names the first finding that blocks, so a refusal is clear
// even when the stored report, made with older settings, shows none.
func blockedError(name string, report policy.Report) error {
	for _, finding := range report.Findings {
		if finding.Severity >= policy.Need {
			return fmt.Errorf("%w: %s: %s %s", ErrBlocked, name, finding.Rule, finding.Message)
		}
	}
	return fmt.Errorf("%w: %s", ErrBlocked, name)
}

// statusAfter is passed for a PASS; failed while another iteration may
// repair it; needs_human once nothing more will be tried.
func statusAfter(verdict sandbox.Verdict, canRetry bool) string {
	switch {
	case verdict.Passed():
		return store.StatusPassed
	case canRetry:
		return store.StatusFailed
	}
	return store.StatusNeedsHuman
}

// repair asks the repairer for a new plan and runs it through the same
// gates as the first plan; it becomes a new generation.
func repair(ctx context.Context, dependencies Dependencies, options Options, result *Result, verdict sandbox.Verdict, iteration int) error {
	_, rejected, err := repaired(ctx, dependencies, options, result, verdict)
	result.Notices = append(result.Notices, rejected...)
	if err != nil {
		return err
	}
	if result.Report.Blocked() {
		return fmt.Errorf("the repaired plan is blocked by the policy gate")
	}
	options.Edited = false
	return persist(ctx, dependencies, options, result, iteration, store.ActionGenerate)
}

// repaired lays the repairer's answer over result's plan, keeping only the
// changes a repair may make (ir.MergeRepair), and renders and gates it
// from the plan; call is the repairer's even when its answer is no repair,
// and rejected says what was left out.
func repaired(ctx context.Context, dependencies Dependencies, options Options, result *Result, verdict sandbox.Verdict) (call llm.Call, rejected []string, err error) {
	leaveModel, err := dependencies.enter(ctx, ClassModel, StepRepair)
	if err != nil {
		return call, nil, err
	}
	proposal, call, err := dependencies.Repairer.Repair(ctx, result.Plan, verdict)
	leaveModel()
	if err != nil {
		return call, nil, fmt.Errorf("%w: %w", ErrNoRepair, err)
	}
	plan, rejected := ir.MergeRepair(result.Plan, proposal)
	for _, key := range setHostPorts(plan, options.Ports, chosenPort) {
		result.Notices = append(result.Notices, fmt.Sprintf(unmatchedPortNote, key))
	}
	for _, key := range setMounts(plan, options.Mounts) {
		result.Notices = append(result.Notices, fmt.Sprintf(unmatchedMountNote, key))
	}
	if samePlan(plan, result.Plan) {
		return call, rejected, fmt.Errorf("%w: it changes nothing a repair may change", ErrNoRepair)
	}
	plan.Unfilled = rules.Gaps(plan)
	result.Plan, result.Call = plan, call
	options.Edited = false
	input := policyInput(ctx, dependencies, plan, result.Source, options)
	input.Images = result.Checks
	known, err := knownValues(ctx, dependencies, result.Plan.App.Name, nil)
	if err != nil {
		return call, rejected, err
	}
	return call, rejected, renderAndGate(ctx, dependencies, options, result, input, known)
}

// Revalidate runs a stored project's latest generation once more, as the
// `validate` command asks; it never repairs.
func Revalidate(ctx context.Context, dependencies Dependencies, name string) (*Stored, sandbox.Verdict, error) {
	timed, dependencies := measured(dependencies)
	// A test run on its own reports no steps: the whole of it is the
	// validation.
	timed.step(Step{Name: StepValidate, State: StateRunning})
	stored, verdict, err := revalidate(ctx, dependencies, name)
	timed.step(Step{Name: StepValidate, State: StateDone})
	timed.record(ctx, dependencies, RunValidate, "", name, err)
	return stored, verdict, err
}

func revalidate(ctx context.Context, dependencies Dependencies, name string) (*Stored, sandbox.Verdict, error) {
	stored, err := Load(ctx, dependencies.Workspace, name)
	if err != nil {
		return nil, sandbox.Verdict{}, err
	}
	report, err := regate(ctx, dependencies, stored)
	if err != nil {
		return stored, sandbox.Verdict{}, err
	}
	if report.Blocked() {
		return stored, sandbox.Verdict{}, blockedError(name, report)
	}
	if err := dependencies.Sandbox.RequireCompose(ctx); err != nil {
		return stored, sandbox.Verdict{}, err
	}
	env, err := stored.EnvFile(Revealed)
	if err != nil {
		return stored, sandbox.Verdict{}, err
	}
	files := Files{Compose: []byte(stored.Generation.ComposeYAML), Env: env, Config: stored.Generation.Files}
	leaveSandbox, err := dependencies.enter(ctx, ClassSandbox, StepValidate)
	if err != nil {
		return stored, sandbox.Verdict{}, err
	}
	verdict, err := dependencies.Sandbox.Validate(ctx, sandboxInput(stored.Plan, files, stored.Values, stored.Generation.Iteration, stored.Options.BenignLogPatterns))
	leaveSandbox()
	if err != nil {
		return stored, verdict, err
	}
	err = record(ctx, dependencies.Workspace, stored.Project, stored.Generation, verdict, statusAfter(verdict, false))
	return stored, verdict, err
}

func sandboxInput(plan *ir.IR, files Files, values map[string]string, iteration int, benign []string) sandbox.Input {
	input := sandbox.Input{Project: plan.App.Name, Compose: files.Compose, Env: files.Env, SecretFiles: plan.SecretFiles(values),
		ConfigFiles: files.Config, Iteration: iteration,
		Published: map[string][]string{}, CompletedOK: map[string]bool{}, Probe: httpProbe(plan), Benign: benign}
	for _, service := range plan.Services {
		for _, port := range service.Ports {
			if port.Publish {
				input.Published[service.Name] = append(input.Published[service.Name], strconv.Itoa(port.Container)+"/"+port.Protocol)
			}
		}
		input.CompletedOK[service.Name] = service.Role == ir.RoleInit
	}
	input.Secrets = secretValues(plan, values)
	return input
}

// secretValues are the plan's secret values long enough to look for in
// text that must not show them.
func secretValues(plan *ir.IR, values map[string]string) []string {
	var secrets []string
	for _, entry := range plan.EnvFile {
		if value := values[entry.Key]; entry.Secret && len(value) >= minimumSecret {
			secrets = append(secrets, value)
		}
	}
	return secrets
}

// gateYAML runs the YAML gate on compose.yaml as written and as Docker
// Compose reads it at run time, interpolated with env and the variables the
// sandbox passes the docker CLI: a value safe as written, such as
// ./secrets/${NAME}, can resolve to a path or an identity the gate refuses.
// A file that does not resolve cannot run, so it is refused too. Secret
// values never reach a finding's message.
func gateYAML(ctx context.Context, project *types.Project, compose, env []byte, secrets []string, input policy.Input) policy.Report {
	report := policy.EvaluateYAML(ctx, project, compose, input)
	environment, err := sandbox.ComposeEnvironment(env)
	var effective *types.Project
	if err == nil {
		effective, err = composefile.Load(ctx, composeFileName, compose, environment, true)
	}
	if err != nil {
		return report.Merge(policy.Report{Findings: []policy.Finding{{Rule: unresolvedRule, Severity: policy.Deny,
			Message: fmt.Sprintf(unresolvedMessage, hideSecrets(err.Error(), secrets))}}})
	}
	resolved := policy.EvaluateYAML(ctx, effective, compose, input)
	for index := range resolved.Findings {
		resolved.Findings[index].Message = hideSecrets(resolved.Findings[index].Message, secrets)
	}
	return report.Merge(resolved)
}

func hideSecrets(text string, secrets []string) string {
	for _, secret := range secrets {
		text = strings.ReplaceAll(text, secret, redact.Mask)
	}
	return text
}

// httpProbe is the plan's probe when it names a TCP port of its service:
// an HTTP request cannot reach a UDP one, so such a probe is not run.
func httpProbe(plan *ir.IR) ir.Probe {
	service, found := plan.Service(plan.Probe.Service)
	if !found {
		return ir.Probe{}
	}
	tcp := slices.ContainsFunc(service.Ports, func(port ir.Port) bool {
		return port.Container == plan.Probe.Port && port.Protocol == ir.ProtocolTCP
	})
	if !tcp {
		return ir.Probe{}
	}
	return plan.Probe
}

// record keeps the verdict with its generation, the scrubbed logs in a 0600
// file, the project status, and an audit entry. A pass also removes the
// untested versions before it, and the audit entry counts them.
func record(ctx context.Context, workspace *workspace.Workspace, project store.Project, generation store.Generation, verdict sandbox.Verdict, status string) error {
	directory := filepath.Join(workspace.Paths.ProjectsDir(), project.Slug, logsDirName)
	if err := os.MkdirAll(directory, logDirMode); err != nil {
		return err
	}
	logsPath := filepath.Join(directory, fmt.Sprintf("%s-%d.log", generation.ID, verdict.Iteration))
	content := startHeader + verdict.StartOutput + logsHeader + verdict.Logs
	if err := os.WriteFile(logsPath, []byte(content), logFileMode); err != nil {
		return err
	}
	encoded, err := json.Marshal(verdict)
	if err != nil {
		return err
	}
	return workspace.Store.CompleteValidation(ctx, store.Validation{
		ProjectID: project.ID, GenerationID: generation.ID, Number: generation.Number, VerdictJSON: string(encoded), LogsPath: logsPath,
		DeployMD: statusLine(generation.DeployMD, describe(verdict)), Status: status, Actor: workspace.Actor,
		Details: func(draftsRemoved int64) map[string]any {
			details := map[string]any{"generation": generation.ID, "iteration": verdict.Iteration, "result": verdict.Result, "reason": verdict.Reason,
				"sandbox": verdict.Project, "limits_enforced": verdict.Sandbox.LimitsEnforced, "rootless": verdict.Sandbox.Rootless}
			if status == store.StatusPassed {
				details[draftsRemovedKey] = draftsRemoved
			}
			return details
		},
	})
}

// KeptLogs reads back the logs record kept for a generation's last run:
// compose's own output, then the services' lines. A run whose file is gone
// has none.
func KeptLogs(generation store.Generation) ([]sandbox.Line, error) {
	start, logs, err := keptRun(generation)
	if err != nil {
		return nil, err
	}
	lines := []sandbox.Line{}
	for _, text := range strings.Split(start, "\n") {
		if strings.TrimSpace(text) == "" {
			continue
		}
		lines = append(lines, sandbox.Line{Source: sandbox.SourceCompose, Text: text})
	}
	return append(lines, sandbox.ParseLogs(logs)...), nil
}

// keptRun reads back a generation's kept logs file as the run wrote it:
// compose's own output and the services' log lines.
func keptRun(generation store.Generation) (start, logs string, err error) {
	if generation.LogsPath == "" {
		return "", "", nil
	}
	content, err := os.ReadFile(generation.LogsPath)
	if errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	start, logs, _ = strings.Cut(strings.TrimPrefix(string(content), startHeader), logsHeader)
	return start, logs, nil
}

// describe is the one-line validation status written into DEPLOY.md.
func describe(verdict sandbox.Verdict) string {
	text := fmt.Sprintf("%s on %s in %s (iteration %d, sandbox %s", verdict.Result, time.Now().UTC().Format(time.DateOnly),
		verdict.Duration.Round(time.Second), verdict.Iteration, verdict.Sandbox.Tier)
	if verdict.Sandbox.Rootless {
		text += ", rootless"
	}
	if !verdict.Sandbox.LimitsEnforced {
		text += ", resource limits not enforced"
	}
	text += ")"
	if !verdict.Passed() {
		text += " · " + verdict.Reason + ": " + verdict.Detail
	}
	if verdict.Passed() && !verdict.Ready() {
		text += " · started, not proven ready: " + strings.Join(verdict.Unproven, "; ")
	}
	if len(verdict.Withheld) > 0 {
		text += " · untested here: " + strings.Join(verdict.Withheld, "; ")
	}
	return text
}

// untestedDeploy is DEPLOY.md for a version no run has tested yet, whatever
// text it was built from: its status says so, naming base, the version it
// was changed from, when that one was tested, and a compose.yaml edited by
// hand says the steps follow the plan.
func untestedDeploy(deploy string, base store.Generation, edited bool) string {
	status := notValidated
	if verdict, tested := StoredVerdict(base); tested {
		status += fmt.Sprintf(changedFromNote, base.Number, verdict.Result)
	}
	deploy = statusLine(deploy, status)
	if !edited || strings.Contains(deploy, handEditedNote) {
		return deploy
	}
	lines := strings.Split(deploy, "\n")
	index := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, statusLinePrefix) })
	return strings.Join(slices.Insert(lines, index+1, handEditedNote), "\n")
}

// claimsValidation reports whether DEPLOY.md's status says a run tested it.
func claimsValidation(deploy string) bool {
	for line := range strings.SplitSeq(deploy, "\n") {
		if strings.HasPrefix(line, statusLinePrefix) {
			return !strings.HasPrefix(line, statusLinePrefix+notValidated)
		}
	}
	return false
}

func statusLine(deploy, status string) string {
	lines := strings.Split(deploy, "\n")
	for index, line := range lines {
		if strings.HasPrefix(line, statusLinePrefix) {
			lines[index] = statusLinePrefix + status
		}
	}
	return strings.Join(lines, "\n")
}

func janitorNotice(removed []string, err error) string {
	if err != nil {
		return "could not check for stale sandboxes: " + err.Error()
	}
	return "removed stale sandboxes left by an earlier run: " + strings.Join(removed, ", ")
}

func samePlan(left, right *ir.IR) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && string(leftJSON) == string(rightJSON)
}

// Observed checks a version's memory limits against what the newest
// passing run of its project measured. That run may be of this version,
// after its report was made, or of an earlier one. Only passed verdicts
// are read, newest first, and no further than the first that measured.
func Observed(ctx context.Context, stored *Stored, database *store.Store) (policy.Report, error) {
	measured, err := peaks(ctx, database, stored.Project.ID)
	if err != nil || len(measured) == 0 {
		return policy.Report{}, err
	}
	project, err := composefile.Load(ctx, composeFileName, []byte(stored.Generation.ComposeYAML), nil, false)
	if err != nil {
		return policy.Report{}, fmt.Errorf("%w: %w", ErrComposeInvalid, err)
	}
	return policy.EvaluateObserved(project, measured), nil
}

// peaks is the peak memory per service of the newest passing run that
// measured any; runs from before peaks were kept, or whose stats failed,
// measured none.
func peaks(ctx context.Context, database *store.Store, projectID string) (map[string]int64, error) {
	var measured map[string]int64
	err := database.PassedVerdicts(ctx, projectID, func(encoded string) bool {
		measured = peaksOf(encoded)
		return len(measured) == 0
	})
	return measured, err
}

// peaksOf is the peak memory per service a verdict measured.
func peaksOf(encoded string) map[string]int64 {
	var verdict sandbox.Verdict
	if json.Unmarshal([]byte(encoded), &verdict) != nil {
		return nil
	}
	measured := map[string]int64{}
	for _, state := range verdict.Services {
		if state.PeakMemoryBytes > 0 {
			measured[state.Service] = max(measured[state.Service], state.PeakMemoryBytes)
		}
	}
	return measured
}

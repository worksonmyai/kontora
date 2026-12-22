package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/worksonmyai/kontora/internal/runoutput"
)

const (
	ResultVersion      = 1
	GraphResultVersion = 2
	WaitResultVersion  = 3
	MaxResultBytes     = 32 * 1024

	ResultVersionEnvVar         = "KONTORA_RESULT_VERSION"
	InvocationIDEnvVar          = "KONTORA_INVOCATION_ID"
	ResultTicketEnvVar          = "KONTORA_RESULT_TICKET"
	ResultStageEnvVar           = "KONTORA_RESULT_STAGE"
	ResultFileEnvVar            = "KONTORA_RESULT_FILE"
	ResultAutomationEnvVar      = "KONTORA_RESULT_AUTOMATION"
	ResultRunNumberEnvVar       = "KONTORA_RESULT_RUN_NUMBER"
	ResultVerdictsEnvVar        = "KONTORA_RESULT_VERDICTS"
	AllowStageFailureEnvVar     = "KONTORA_ALLOW_STAGE_FAILURE"
	AllowOutputsEnvVar          = "KONTORA_RESULT_ALLOW_OUTPUTS"
	ResultWorktreeEnvVar        = "KONTORA_RESULT_WORKTREE"
	ArtifactDirEnvVar           = "KONTORA_ARTIFACT_DIR"
	ArtifactTitleEnvVar         = "KONTORA_ARTIFACT_TITLE"
	ExitCodeCompletionEnvVar    = "KONTORA_EXIT_CODE_COMPLETION"
	WakeMaxEnvVar               = "KONTORA_WAKE_MAX"
	CheckTimeoutEnvVar          = "KONTORA_CHECK_TIMEOUT"
	WorkflowExecutionIDEnvVar   = "KONTORA_WORKFLOW_EXECUTION_ID"
	NodeVisitIDEnvVar           = "KONTORA_NODE_VISIT_ID"
	DefinitionFingerprintEnvVar = "KONTORA_DEFINITION_FINGERPRINT"
)

// Result describes only the assigned stage, not whole-ticket acceptance.
// A blocked result requires a concrete next step; complete may omit it.
type Result struct {
	Outcome  string             `json:"outcome"`
	Summary  string             `json:"summary"`
	NextStep string             `json:"next_step,omitempty"`
	Verdict  string             `json:"verdict,omitempty"`
	Wait     *WaitRequest       `yaml:"wait,omitempty" json:"wait,omitempty"`
	Outputs  *runoutput.Outputs `json:"outputs,omitempty"`
	// Question, Children and Evidence belong to SupervisorResultVersion only.
	Question *SupervisorQuestion `json:"question,omitempty"`
	Children []string            `json:"children,omitempty"`
	Evidence *SupervisorEvidence `json:"evidence,omitempty"`
}

// Invocation is daemon-owned context for one physical launch. ResultPath must
// be a fresh, absolute artifact path for that invocation, including on retries.
// The result payload cannot override any of this context.
type Invocation struct {
	Version      int      `json:"version"`
	ID           string   `json:"id"`
	TicketID     string   `json:"ticket_id,omitempty"`
	Stage        string   `json:"stage,omitempty"`
	AutomationID string   `json:"automation_id,omitempty"`
	RunNumber    uint64   `json:"run_number,omitempty"`
	ResultPath   string   `json:"result_path"`
	Verdicts     []string `json:"verdicts,omitempty"`
	AllowOutputs bool     `json:"allow_outputs,omitempty"`
	// Worktree identifies the checkout even when an artifact invocation
	// captures from its private authoring directory instead.
	Worktree              string        `json:"worktree,omitempty"`
	ArtifactDir           string        `yaml:"artifact_dir,omitempty" json:"artifact_dir,omitempty"`
	ArtifactTitle         string        `yaml:"artifact_title,omitempty" json:"artifact_title,omitempty"`
	AllowStageFailure     bool          `json:"allow_stage_failure,omitempty"`
	ExitCodeCompletion    bool          `json:"exit_code_completion,omitempty"`
	WorkflowExecutionID   string        `json:"workflow_execution_id,omitempty"`
	NodeVisitID           string        `json:"node_visit_id,omitempty"`
	DefinitionFingerprint string        `json:"definition_fingerprint,omitempty"`
	WakeMax               int           `yaml:"wake_max,omitempty" json:"wake_max,omitempty"`
	CheckTimeout          time.Duration `yaml:"check_timeout,omitempty" json:"check_timeout,omitempty"`
}

// SubjectID is the daemon-bound ticket or automation, never model input.
func (inv Invocation) SubjectID() string {
	if inv.AutomationID != "" {
		return inv.AutomationID
	}
	return inv.TicketID
}

// Env returns the context to overlay AFTER configured agent environment values.
// Empty values clear inherited context belonging to the other subject kind.
func (inv Invocation) Env() map[string]string {
	allowStageFailure := ""
	if inv.AllowStageFailure {
		allowStageFailure = "1"
	}
	runNumber := ""
	if inv.RunNumber != 0 {
		runNumber = strconv.FormatUint(inv.RunNumber, 10)
	}
	verdicts, executionID, visitID, fingerprint := "", "", "", ""
	if inv.Version == GraphResultVersion || inv.Version == WaitResultVersion {
		declared := inv.Verdicts
		if declared == nil {
			declared = []string{}
		}
		data, _ := json.Marshal(declared)
		verdicts = string(data)
		executionID, visitID, fingerprint = inv.WorkflowExecutionID, inv.NodeVisitID, inv.DefinitionFingerprint
	}
	wakeMax, checkTimeout := "", ""
	if inv.Version == WaitResultVersion {
		wakeMax = strconv.Itoa(inv.WakeMax)
		checkTimeout = inv.CheckTimeout.String()
	}
	exitCodeCompletion := ""
	if inv.ExitCodeCompletion {
		exitCodeCompletion = "1"
	}
	allowOutputs, worktree := "", ""
	if inv.AllowOutputs {
		allowOutputs, worktree = "1", inv.Worktree
	}
	return map[string]string{
		AllowStageFailureEnvVar:     allowStageFailure,
		AllowOutputsEnvVar:          allowOutputs,
		ResultWorktreeEnvVar:        worktree,
		ArtifactDirEnvVar:           inv.ArtifactDir,
		ArtifactTitleEnvVar:         inv.ArtifactTitle,
		ExitCodeCompletionEnvVar:    exitCodeCompletion,
		WakeMaxEnvVar:               wakeMax,
		CheckTimeoutEnvVar:          checkTimeout,
		ResultVerdictsEnvVar:        verdicts,
		WorkflowExecutionIDEnvVar:   executionID,
		NodeVisitIDEnvVar:           visitID,
		DefinitionFingerprintEnvVar: fingerprint,
		ResultAutomationEnvVar:      inv.AutomationID,
		ResultRunNumberEnvVar:       runNumber,
		ResultVersionEnvVar:         strconv.Itoa(inv.Version),
		InvocationIDEnvVar:          inv.ID,
		ResultTicketEnvVar:          inv.TicketID,
		ResultStageEnvVar:           inv.Stage,
		ResultFileEnvVar:            inv.ResultPath,
	}
}

// InvocationFromEnv fails closed outside an invocation or on incompatible
// versions. It does not infer context from the working directory or ticket store.
func (inv *Invocation) loadAutomationEnv(run string) error {
	if inv.Version == SupervisorResultVersion {
		return fmt.Errorf("supervisor results require ticket context")
	}
	if inv.TicketID != "" || inv.Stage != "" {
		return fmt.Errorf("result invocation cannot mix ticket and automation context")
	}
	if !safeInvocationComponent(inv.AutomationID) {
		return fmt.Errorf("%s must be a nonempty safe identifier", ResultAutomationEnvVar)
	}
	n, err := strconv.ParseUint(run, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != run {
		return fmt.Errorf("%s must be a positive canonical run number", ResultRunNumberEnvVar)
	}
	inv.RunNumber = n
	return nil
}

func InvocationFromEnv(getenv func(string) string) (Invocation, error) {
	if getenv == nil {
		return Invocation{}, fmt.Errorf("result invocation environment is unavailable")
	}
	version := getenv(ResultVersionEnvVar)
	n, err := strconv.Atoi(version)
	if err != nil || n < ResultVersion || n > SupervisorResultVersion || strconv.Itoa(n) != version {
		return Invocation{}, fmt.Errorf("%s must be 1, 2, 3 or 4, got %q", ResultVersionEnvVar, version)
	}
	inv := Invocation{Version: n, ID: getenv(InvocationIDEnvVar), TicketID: getenv(ResultTicketEnvVar), Stage: getenv(ResultStageEnvVar), AutomationID: getenv(ResultAutomationEnvVar), ResultPath: getenv(ResultFileEnvVar)}
	if inv.Version == GraphResultVersion || inv.Version == WaitResultVersion {
		if err := inv.loadGraphEnv(getenv); err != nil {
			return Invocation{}, err
		}
	}
	if inv.Version == WaitResultVersion {
		if err := inv.loadWaitEnv(getenv); err != nil {
			return Invocation{}, err
		}
	} else if getenv(WakeMaxEnvVar) != "" || getenv(CheckTimeoutEnvVar) != "" {
		return Invocation{}, fmt.Errorf("wait capabilities require result version 3")
	}
	if !safeInvocationComponent(inv.ID) {
		return Invocation{}, fmt.Errorf("%s must be a nonempty safe identifier", InvocationIDEnvVar)
	}
	run := getenv(ResultRunNumberEnvVar)
	if inv.AutomationID != "" || run != "" {
		if err := inv.loadAutomationEnv(run); err != nil {
			return Invocation{}, err
		}
	} else {
		if !safeInvocationComponent(inv.TicketID) {
			return Invocation{}, fmt.Errorf("%s must be a nonempty safe identifier", ResultTicketEnvVar)
		}
		if !validResultText(inv.Stage) || strings.TrimSpace(inv.Stage) == "" || !SafeStage(inv.Stage) {
			return Invocation{}, fmt.Errorf("%s must be a nonblank UTF-8 stage name without NUL or path separators", ResultStageEnvVar)
		}
	}
	if raw := getenv(AllowStageFailureEnvVar); raw != "" {
		if raw != "1" || inv.AutomationID != "" || inv.Version == SupervisorResultVersion {
			return Invocation{}, fmt.Errorf("%s requires 1 and a pipeline ticket invocation", AllowStageFailureEnvVar)
		}
		inv.AllowStageFailure = true
	}
	if err := inv.loadExitCodeCompletion(getenv(ExitCodeCompletionEnvVar)); err != nil {
		return Invocation{}, err
	}
	if err := inv.loadOutputsEnv(getenv); err != nil {
		return Invocation{}, err
	}
	if err := validateResultPath(inv.ResultPath); err != nil {
		return Invocation{}, fmt.Errorf("%s: %w", ResultFileEnvVar, err)
	}
	return inv, nil
}

func (inv Invocation) canReportArtifact() bool {
	return inv.Version == GraphResultVersion && inv.AllowOutputs && !inv.ExitCodeCompletion && len(inv.Verdicts) == 0
}

func (inv Invocation) validateArtifactTitle() error {
	title := inv.ArtifactTitle
	if inv.ArtifactDir == "" {
		if title != "" {
			return fmt.Errorf("%s requires %s", ArtifactTitleEnvVar, ArtifactDirEnvVar)
		}
		return nil
	}
	if title == "" || title != strings.TrimSpace(title) || !validResultText(title) || strings.ContainsAny(title, "\r\n") {
		return fmt.Errorf("%s must be a nonblank, trimmed single line", ArtifactTitleEnvVar)
	}
	return nil
}

func (inv *Invocation) loadOutputsEnv(getenv func(string) string) error {
	worktree := getenv(ResultWorktreeEnvVar)
	inv.ArtifactDir = getenv(ArtifactDirEnvVar)
	inv.ArtifactTitle = getenv(ArtifactTitleEnvVar)
	if err := inv.validateArtifactTitle(); err != nil {
		return err
	}
	raw := getenv(AllowOutputsEnvVar)
	if raw == "" {
		if inv.ArtifactDir != "" {
			return fmt.Errorf("%s requires %s", ArtifactDirEnvVar, AllowOutputsEnvVar)
		}
		if worktree != "" {
			return fmt.Errorf("%s requires %s", ResultWorktreeEnvVar, AllowOutputsEnvVar)
		}
		return nil
	}
	if raw != "1" || (inv.Version != GraphResultVersion && inv.Version != WaitResultVersion) || inv.AutomationID != "" {
		return fmt.Errorf("%s requires a version 2 or 3 graph ticket invocation", AllowOutputsEnvVar)
	}
	inv.AllowOutputs = true
	if inv.ArtifactDir != "" && (inv.ArtifactDir != inv.ResultPath+".artifact" || !inv.canReportArtifact()) {
		return fmt.Errorf("%s requires a version 2 artifact invocation and %s.artifact", ArtifactDirEnvVar, ResultFileEnvVar)
	}
	if worktree != "" && (!validResultText(worktree) || !filepath.IsAbs(worktree) || filepath.Clean(worktree) != worktree) {
		return fmt.Errorf("%s must be a clean absolute path", ResultWorktreeEnvVar)
	}
	inv.Worktree = worktree
	return nil
}

func (inv *Invocation) loadExitCodeCompletion(raw string) error {
	if raw == "" {
		return nil
	}
	if raw != "1" || inv.Version != GraphResultVersion || inv.AutomationID != "" || len(inv.Verdicts) != 0 {
		return fmt.Errorf("%s requires a version 2 graph ticket invocation without verdicts", ExitCodeCompletionEnvVar)
	}
	inv.ExitCodeCompletion = true
	return nil
}

func (inv *Invocation) loadGraphEnv(getenv func(string) string) error {
	raw := getenv(ResultVerdictsEnvVar)
	if !utf8.ValidString(raw) || json.Unmarshal([]byte(raw), &inv.Verdicts) != nil || inv.Verdicts == nil || !validJSONUnicode([]byte(raw)) {
		return fmt.Errorf("%s must be a JSON array of verdict strings", ResultVerdictsEnvVar)
	}
	if err := validateVerdicts(inv.Verdicts); err != nil {
		return fmt.Errorf("%s: %w", ResultVerdictsEnvVar, err)
	}
	inv.WorkflowExecutionID = getenv(WorkflowExecutionIDEnvVar)
	inv.NodeVisitID = getenv(NodeVisitIDEnvVar)
	inv.DefinitionFingerprint = getenv(DefinitionFingerprintEnvVar)
	for _, id := range []string{inv.WorkflowExecutionID, inv.NodeVisitID, inv.DefinitionFingerprint} {
		if id != "" && !safeInvocationComponent(id) {
			return fmt.Errorf("graph execution identity must contain safe identifiers")
		}
	}
	return nil
}

func (inv *Invocation) loadWaitEnv(getenv func(string) string) error {
	raw := getenv(WakeMaxEnvVar)
	wakeMax, err := strconv.Atoi(raw)
	if err != nil || wakeMax <= 0 || strconv.Itoa(wakeMax) != raw {
		return fmt.Errorf("%s must be a positive canonical integer", WakeMaxEnvVar)
	}
	timeout, err := time.ParseDuration(getenv(CheckTimeoutEnvVar))
	if err != nil || timeout <= 0 {
		return fmt.Errorf("%s must be a positive duration", CheckTimeoutEnvVar)
	}
	inv.WakeMax, inv.CheckTimeout = wakeMax, timeout
	if inv.AutomationID != "" || getenv(ResultRunNumberEnvVar) != "" {
		return fmt.Errorf("wait capabilities require ticket graph context")
	}
	for _, id := range []string{inv.WorkflowExecutionID, inv.NodeVisitID, inv.DefinitionFingerprint} {
		if !safeInvocationComponent(id) {
			return fmt.Errorf("version 3 requires graph execution identity")
		}
	}
	return nil
}

func safeInvocationComponent(s string) bool {
	return validResultText(s) && SafeStage(s) && !strings.ContainsAny(s, `*?[]`) && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func validateResultPath(path string) error {
	if !validResultText(path) || !filepath.IsAbs(path) || filepath.Clean(path) != path || filepath.Dir(path) == path {
		return fmt.Errorf("result path must be a clean absolute file path")
	}
	return nil
}

func validResultText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, '\x00') }

func validateResult(result Result) error {
	if result.Outcome != "complete" && result.Outcome != "blocked" && result.Outcome != "waiting" && result.Outcome != "failed" {
		return fmt.Errorf("invalid result outcome")
	}
	if result.Outcome == "failed" && (result.NextStep != "" || result.Verdict != "" || result.Outputs != nil || result.Wait != nil) {
		return fmt.Errorf("failed result accepts only outcome and summary")
	}
	if !validResultText(result.Summary) || strings.TrimSpace(result.Summary) == "" {
		return fmt.Errorf("summary must be nonempty UTF-8 without NUL")
	}
	if !validResultText(result.NextStep) {
		return fmt.Errorf("next_step must be UTF-8 without NUL")
	}
	if (result.Outcome == "blocked" || result.Outcome == "waiting") && strings.TrimSpace(result.NextStep) == "" {
		return fmt.Errorf("%s result requires next_step", result.Outcome)
	}
	if result.Outcome == "waiting" {
		if result.Wait == nil || result.Verdict != "" {
			return fmt.Errorf("waiting result requires wait and forbids verdict")
		}
		if err := ValidateWaitRequest(*result.Wait); err != nil {
			return err
		}
	} else if result.Wait != nil {
		return fmt.Errorf("wait is only supported on waiting results")
	}
	if result.Verdict != "" && (!validResultText(result.Verdict) || strings.TrimSpace(result.Verdict) == "") {
		return fmt.Errorf("verdict must be nonblank UTF-8 without NUL")
	}
	return nil
}

func validateVerdicts(verdicts []string) error {
	seen := make(map[string]bool, len(verdicts))
	for _, verdict := range verdicts {
		if !validResultText(verdict) || strings.TrimSpace(verdict) == "" {
			return fmt.Errorf("declared verdicts must be nonblank UTF-8 without NUL")
		}
		if seen[verdict] {
			return fmt.Errorf("duplicate declared verdict %q", verdict)
		}
		seen[verdict] = true
	}
	return nil
}

// GraphVerdictFitsResult reports whether the verdict fits in a minimal complete result.
func GraphVerdictFitsResult(verdict string) bool {
	// A nonblank one-byte summary is sufficient; next_step is optional.
	size := len(`{"outcome":"complete","summary":"x","verdict":""}`) + len(verdict)
	for i := 0; i < len(verdict) && size <= MaxResultBytes; i++ {
		switch c := verdict[i]; c {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			size++
		default:
			if c < 0x20 {
				size += 5 // \u00XX
			}
		}
	}
	return size <= MaxResultBytes
}

func ValidateGraphResult(result Result, verdicts []string) error {
	if err := (Invocation{Version: GraphResultVersion}).validateVersionResult(result); err != nil {
		return err
	}
	return validateGraphVerdict(result, verdicts)
}

func validateGraphVerdict(result Result, verdicts []string) error {
	if err := validateVerdicts(verdicts); err != nil {
		return err
	}
	if result.Verdict == "" {
		if result.Outcome == "complete" && len(verdicts) != 0 {
			return fmt.Errorf("complete graph result requires a declared verdict")
		}
		return nil
	}
	if slices.Contains(verdicts, result.Verdict) {
		return nil
	}
	return fmt.Errorf("undeclared verdict %q", result.Verdict)
}

func resultFieldAllowed(version int, key string) bool {
	switch key {
	case "outcome", "summary", "next_step":
		return true
	case "verdict", "outputs":
		return version == GraphResultVersion || version == WaitResultVersion
	case "wait":
		return version == WaitResultVersion
	case "question", "children", "evidence":
		return version == SupervisorResultVersion
	}
	return false
}

func resultVersion(versions []int) (int, error) {
	if len(versions) == 0 {
		return ResultVersion, nil
	}
	if len(versions) != 1 || (versions[0] != ResultVersion && versions[0] != GraphResultVersion && versions[0] != WaitResultVersion && versions[0] != SupervisorResultVersion) {
		return 0, fmt.Errorf("result version must be 1, 2, 3 or 4")
	}
	return versions[0], nil
}

func checkResultBytes(data []byte) error {
	if len(data) > MaxResultBytes {
		return fmt.Errorf("result exceeds %d bytes", MaxResultBytes)
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("result must be UTF-8 without NUL")
	}
	return nil
}

// DecodeResult rejects fields that encoding/json would otherwise ignore or normalize.
// The optional version defaults to version 1. Version 2 adds verdicts and
// delivery outputs; version 3 also supports durable wait requests.
func DecodeResult(data []byte, versions ...int) (Result, error) {
	version, err := resultVersion(versions)
	if err != nil {
		return Result{}, err
	}
	return Invocation{Version: version}.DecodeResult(data)
}

func (inv Invocation) DecodeResult(data []byte) (Result, error) {
	version := inv.Version
	if err := checkResultBytes(data); err != nil {
		return Result{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil {
		return Result{}, fmt.Errorf("decoding result: %w", err)
	}
	if token != json.Delim('{') {
		return Result{}, fmt.Errorf("result must be a JSON object")
	}
	fields := make(map[string]string, 6)
	var result Result
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return Result{}, fmt.Errorf("decoding result key: %w", err)
		}
		key, ok := token.(string)
		if !ok || !resultFieldAllowed(version, key) {
			return Result{}, fmt.Errorf("unknown result field %q", token)
		}
		if _, exists := fields[key]; exists {
			return Result{}, fmt.Errorf("duplicate result field %q", key)
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return Result{}, fmt.Errorf("decoding %s: %w", key, err)
		}
		var value string
		switch key {
		case "question", "children", "evidence":
			err = decodeSupervisorField(key, raw, &result)
		case "outputs":
			result.Outputs, err = decodeOutputs(raw)
		case "wait":
			result.Wait = &WaitRequest{}
			if err := json.Unmarshal(raw, result.Wait); err != nil {
				return Result{}, fmt.Errorf("decoding wait: %w", err)
			}
		default:
			value, err = decodeResultString(key, raw)
		}
		if err != nil {
			return Result{}, err
		}
		fields[key] = value
	}
	if _, err := dec.Token(); err != nil {
		return Result{}, fmt.Errorf("closing result object: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return Result{}, fmt.Errorf("unexpected data after result object")
	}
	if verdict, present := fields["verdict"]; present && strings.TrimSpace(verdict) == "" {
		return Result{}, fmt.Errorf("verdict must be nonblank when present")
	}
	result.Outcome, result.Summary = fields["outcome"], fields["summary"]
	result.NextStep, result.Verdict = fields["next_step"], fields["verdict"]
	if result.Outcome == "failed" && len(fields) != 2 {
		return Result{}, fmt.Errorf("failed result accepts only outcome and summary")
	}
	if err := inv.validateVersionResult(result); err != nil {
		return Result{}, err
	}
	return result, nil
}

func decodeResultString(key string, raw json.RawMessage) (string, error) {
	if len(raw) == 0 || raw[0] != '"' {
		return "", fmt.Errorf("%s must be a string", key)
	}
	if !validJSONUnicode(raw) {
		return "", fmt.Errorf("%s contains an unpaired Unicode surrogate", key)
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("decoding %s: %w", key, err)
	}
	return value, nil
}

// encoding/json replaces lone UTF-16 surrogates with U+FFFD; reject them rather
// than silently changing submitted text. The input is already syntactically JSON.
func validJSONUnicode(raw []byte) bool {
	for i := 1; i < len(raw)-1; i++ {
		if raw[i] != '\\' {
			continue
		}
		i++
		if raw[i] != 'u' {
			continue
		}
		n, _ := strconv.ParseUint(string(raw[i+1:i+5]), 16, 16)
		i += 4
		if n >= 0xdc00 && n <= 0xdfff {
			return false
		}
		if n < 0xd800 || n > 0xdbff {
			continue
		}
		if i+6 >= len(raw) || raw[i+1] != '\\' || raw[i+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(raw[i+3:i+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

func ReadResult(path string, versions ...int) (Result, error) {
	result, _, err := InspectResult(path, versions...)
	return result, err
}

// InspectResult distinguishes initial absence from a file disappearing after inspection.
func InspectResult(path string, versions ...int) (result Result, absent bool, err error) {
	version, err := resultVersion(versions)
	if err != nil {
		return Result{}, false, err
	}
	return Invocation{Version: version, ResultPath: path}.InspectResult()
}

func (inv Invocation) InspectResult() (Result, bool, error) {
	return inv.inspectResult(os.Open)
}

func (inv Invocation) inspectResult(open func(string) (*os.File, error)) (Result, bool, error) {
	path := inv.ResultPath
	if err := validateResultPath(path); err != nil {
		return Result{}, false, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return Result{}, errors.Is(err, os.ErrNotExist), err
	}
	if !info.Mode().IsRegular() {
		return Result{}, false, fmt.Errorf("result artifact is not a regular file: %s", path)
	}
	f, err := open(path)
	if err != nil {
		return Result{}, false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxResultBytes+1))
	if err != nil {
		return Result{}, false, err
	}
	if string(data) == closedResultMarker {
		return Result{}, false, errResultClosed
	}
	result, err := inv.DecodeResult(data)
	return result, false, err
}

const closedResultMarker = "kontora: result closed without a report\n"

var errResultClosed = errors.New("invocation no longer accepts a result")

// CloseAbsentResult and PublishResult compete for the same path. Only one can
// succeed. A closed path stays occupied so a late publisher cannot report.
func CloseAbsentResult(path string) (bool, error) {
	if err := validateResultPath(path); err != nil {
		return false, err
	}
	err := linkResult(path, []byte(closedResultMarker))
	if errors.Is(err, os.ErrExist) {
		return false, nil
	}
	return err == nil, err
}

// PublishResult atomically links a fully written private temporary file into
// place, never replacing an existing artifact. duplicate is true only when a
// valid existing artifact has identical decoded fields. A conflicting or invalid
// artifact is an error. This is invocation isolation, not an OS security boundary.
func PublishResult(path string, result Result, versions ...int) (duplicate bool, err error) {
	version, err := resultVersion(versions)
	if err != nil {
		return false, err
	}
	inv := Invocation{Version: version, ResultPath: path}
	if err := inv.validateVersionResult(result); err != nil {
		return false, err
	}
	return inv.publishResult(result)
}

func (inv Invocation) PublishResult(result Result) (bool, error) {
	if err := ValidateInvocationResult(result, inv); err != nil {
		return false, err
	}
	return inv.publishResult(result)
}

func (inv Invocation) publishResult(result Result) (bool, error) {
	path := inv.ResultPath
	if err := validateResultPath(path); err != nil {
		return false, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(result); err != nil {
		return false, err
	}
	// Omit the encoder's newline so a maximum-size JSON object still fits.
	data := bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
	if len(data) > MaxResultBytes {
		return false, fmt.Errorf("result exceeds %d bytes", MaxResultBytes)
	}
	if err := linkResult(path, data); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return false, fmt.Errorf("publishing result: %w", err)
		}
		existing, _, err := inv.InspectResult()
		if errors.Is(err, errResultClosed) {
			return false, err
		}
		if err != nil {
			return false, fmt.Errorf("reading existing result: %w", err)
		}
		if !ResultsEqual(existing, result) {
			return false, fmt.Errorf("conflicting result already published")
		}
		return true, nil
	}
	return false, nil
}

func linkResult(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".result-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Link(f.Name(), path)
}

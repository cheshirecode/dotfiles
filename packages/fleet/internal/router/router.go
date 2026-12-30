// Package router implements deterministic, zero-LLM harness and model routing
// per ADR-0025.
package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/quota"
)

// Precedence source labels recorded on Result.Source (ADR-0025 §1 & §4).
const (
	SourceFlag     = "flag"
	SourceLabel    = "label"
	SourceConfig   = "config"
	SourceEnv      = "env"
	SourceRouter   = "router"
	SourceFallback = "fallback"
)

// Backend names recorded on Result.Backend (ADR-0025 §3 & §4).
const (
	BackendRules = "rules"
	BackendLocal = "local"
)

// ProbeLocal status values for `fleet doctor` (ADR-0025 §4).
const (
	StatusOK     = "ok"
	StatusAbsent = "absent"
	StatusBroken = "broken"
)

// LocalTimeout is the strict request timeout for the optional loopback local
// HTTP classifier (ADR-0025 §3).
const LocalTimeout = 200 * time.Millisecond

// DefaultMinConfidence is the minimum confidence accepted from the local HTTP
// classifier before falling back to deterministic rules.
const DefaultMinConfidence = 0.5

// DefaultHarnessOrder is the ADR-0023/ADR-0025 PATH fallback order.
var DefaultHarnessOrder = config.DefaultHarnessOrder

// Sentinel errors returned by Resolve and ValidateLoopbackURL.
var (
	ErrUnknownLane    = errors.New("unknown lane")
	ErrNonLoopbackURL = errors.New("local router URL must use a loopback host (127.0.0.1, localhost, or ::1)")
)

// LaneSpec defines the Gemini Pro subscription-biased defaults for a standard lane.
type LaneSpec struct {
	Lane           string
	PrimaryHarness string
	DefaultModels  []string
	OptInHarnesses []string
}

var laneSpecs = map[string]LaneSpec{
	"orchestrator": {
		Lane:           "orchestrator",
		PrimaryHarness: "agy",
		// Cost-tiered default (ADR-0025 §2, amended 2026-12-25): coordinators
		// start on Gemini Helium (Medium) — the lightest tier suitable for
		// routine coordination — escalate to Gemini Helium (High) on
		// planning/research keywords, and reach the expensive Orchestrator
		// (Neon) tier only on fleet-scale pressure keyword escalation. No lane
		// defaults to Carbon (owner directive: Helium is the floor).
		DefaultModels: []string{"Gemini Helium (Medium)", "Gemini Helium (High)", "Orchestrator (Neon)"},
	},
	"coder": {
		Lane:           "coder",
		PrimaryHarness: "agy",
		DefaultModels:  []string{"Gemini Helium (Medium)", "Gemini Neon (Medium)"},
	},
	"mechanic": {
		Lane:           "mechanic",
		PrimaryHarness: "agy",
		DefaultModels:  []string{"Gemini Hydrogen (Medium)", "Gemini Helium (Low)"},
	},
	"reviewer": {
		Lane:           "reviewer",
		PrimaryHarness: "agy",
		// Review starts at the flagship Neon tier (high-difficulty lane); deep
		// review keywords escalate effort on the same tier, never down to a
		// lighter tier (Carbon is the lighter/faster Gemini tier).
		DefaultModels:  []string{"Gemini Neon (Medium)", "Gemini Neon (High)"},
		OptInHarnesses: []string{"opencode"},
	},
}

// Request carries the inputs for a single routing decision.
type Request struct {
	Lane    string
	Task    string
	Harness string // Level 1 CLI flag (--harness)
	Model   string // Level 1 CLI flag (--model)
}

// Result matches the ADR-0025 §4 JSON contract.
type Result struct {
	Lane           string  `json:"lane"`
	Harness        string  `json:"harness"`
	Model          string  `json:"model"`
	Source         string  `json:"source"`
	Backend        string  `json:"backend"`
	Fallback       bool    `json:"fallback"`
	FallbackReason string  `json:"fallback_reason,omitempty"`
	Reason         string  `json:"reason"`
	LatencyMS      float64 `json:"latency_ms"`

	// ADR-0028 §3 budget fields, populated only when the opt-in heuristic is
	// active (mode shadow/enforce AND a non-empty snapshot map). They
	// describe the snapshot of the harness SELECTED by the 6-level stack
	// (pre-switch), i.e. what drove the decision; with the heuristic off they
	// stay blank and the JSON is byte-identical to the pre-0028 contract.
	BudgetProvider   string `json:"budget_provider,omitempty"`
	BudgetState      string `json:"budget_state,omitempty"`
	BudgetProbeState string `json:"budget_probe_state,omitempty"`
	BudgetAction     string `json:"budget_action,omitempty"`
}

// Env supplies host interactions so routing is fully deterministic and testable.
type Env struct {
	Getenv     func(string) string
	LookPath   func(string) (string, error)
	Labels     map[string]string
	GetLabels  func(ctx context.Context, termID string) (map[string]string, error)
	Config     *config.Config
	ConfigPath string
	HTTPClient *http.Client
	Now        func() time.Time

	// BudgetMode opts into the ADR-0028 §3 budget heuristic. Empty falls back
	// to quota.ParseBudgetMode(Getenv("BUDGET_AWARE_HEURISTIC")); any value
	// other than shadow/enforce keeps Resolve on the off path.
	BudgetMode quota.BudgetMode
	// BudgetSnapshots carries cached provider budget snapshots keyed by
	// harness name. Callers feed the station's probe cache; Resolve never
	// probes live (ADR-0028 §3: zero LLM calls, zero live subprocesses).
	// Nil or empty disables the heuristic entirely.
	BudgetSnapshots map[string]quota.ProviderBudgetSnapshot
}

func (e *Env) fillDefaults() {
	if e.Getenv == nil {
		e.Getenv = os.Getenv
	}
	if e.LookPath == nil {
		e.LookPath = exec.LookPath
	}
	if e.Now == nil {
		e.Now = time.Now
	}
}

// Decision is returned by a routing Backend.
type Decision struct {
	Harness    string
	Model      string
	Confidence float64
	Reason     string
}

// Backend defines the single interface shared by the built-in rules scorer and
// the optional loopback local HTTP classifier (ADR-0025 §3).
type Backend interface {
	Name() string
	Route(ctx context.Context, lane string, task string) (Decision, error)
}

// ProbeResult reports the three-state status of the optional local classifier.
type ProbeResult struct {
	Status    string  `json:"status"`
	URL       string  `json:"url,omitempty"`
	LatencyMS float64 `json:"latency_ms"`
	Reason    string  `json:"reason"`
}

// NormalizeLane canonicalizes a lane name (lowercases, trims, strips "fleet-").
func NormalizeLane(lane string) string {
	l := strings.ToLower(strings.TrimSpace(lane))
	l = strings.TrimPrefix(l, "fleet-")
	return l
}

// NormalizeHarness maps short harness aliases to their canonical binary name.
func NormalizeHarness(harness string) string {
	h := strings.ToLower(strings.TrimSpace(harness))
	if h == "oc" {
		return "opencode"
	}
	return h
}

// LookupLane returns the LaneSpec for a standard lane name.
func LookupLane(lane string) (LaneSpec, bool) {
	spec, ok := laneSpecs[NormalizeLane(lane)]
	return spec, ok
}

// DefaultModelsForHarness returns static fallback models for catalog recovery.
func DefaultModelsForHarness(harness string) []string {
	switch NormalizeHarness(harness) {
	case "agy":
		return []string{
			"Gemini Carbon (Medium)",
			"Gemini Helium (Low)",
			"Gemini Helium (Medium)",
			"Gemini Hydrogen (Medium)",
			"Gemini Neon (Medium)",
			"Orchestrator (Neon)",
		}
	case "opencode":
		return []string{"default"}
	case "claude":
		return []string{"default"}
	case "codex":
		return []string{"default"}
	case "gemini":
		return []string{"default"}
	default:
		return []string{"default"}
	}
}

// OpenCode effort ladder for the DeepSeek V4.1 Flash default model
// (openrouter/deepseek/deepseek-v4.1-flash). The ladder is low / high / max and has
// NO medium tier: lanes start LOW, hard coding/review keywords escalate to
// HIGH, and only fleet-scale pressure work takes the top MAX budget. The
// effort ladder applies only where the lane keeps the flash model (reviewer);
// coder escalation switches to the heavier glm-5.2 id and coordinators are
// clamped to LOW (OpenCodeModelForLane).
var ocMaxKeywords = []string{"incident", "storm", "multi-lane", "design review"}

// ocHardKeywordsByLane maps a lane to the keywords that escalate its oc
// effort variant from LOW to HIGH, mirroring the agy lane escalation sets.
var ocHardKeywordsByLane = map[string][]string{
	"orchestrator": {"architect", "research", "migration"},
	"coder":        {"architect", "refactor", "concurrency", "migration", "multi-file", "redesign", "complex"},
	"mechanic":     {"architect", "refactor", "concurrency", "migration", "multi-file", "redesign", "complex"},
	"reviewer":     {"security", "audit", "deep", "thorough", "threat", "architect"},
}

// OpenCode model ids used by the lane-determined main-loop mapping
// (ADR-0025 §2). Each id is verified against ~/.config/opencode/opencode.jsonc
// and the `opencode models` listing: the flash id is the opencode.jsonc
// `model` entry, the small id is the `small_model` entry, and the heavy id is
// the GLM flagship configured for heavy coding lanes.
const (
	ocFlashModel = "openrouter/deepseek/deepseek-v4.1-flash"
	ocSmallModel = "openrouter/deepseek/deepseek-v4.1-flash"
	ocHeavyModel = "openrouter/z-ai/glm-5.2"
)

// OpenCodeVariantForLane returns the GLM Flash effort variant a lane starts
// on when the routed harness is opencode and no explicit model is set: every
// standard lane starts LOW — coordinator lanes never sit above LOW fleet-wide
// (root coordinators and lane coordinators on oc respawn), and the expensive
// HIGH/MAX tiers are reached only through keyword escalation
// (OpenCodeVariantForTask). Unknown lanes return "" (no variant).
func OpenCodeVariantForLane(lane string) string {
	switch NormalizeLane(lane) {
	case "orchestrator", "mechanic", "coder", "reviewer":
		return "low"
	default:
		return ""
	}
}

// OpenCodeVariantForTask returns the task-escalated GLM Flash effort variant
// for a lane: the lane default (LOW), HIGH when the task text names hard
// work per the lane's escalation set, and MAX only when it names fleet-scale
// pressure work. Coordinator lanes (orchestrator) are clamped to LOW
// regardless of task text — coordinators never sit above LOW fleet-wide;
// their tier moves live on the agy side and in the lane-to-model mapping.
func OpenCodeVariantForTask(lane, task string) string {
	if NormalizeLane(lane) == "orchestrator" {
		return "low"
	}
	lower := strings.ToLower(task)
	if containsAny(lower, ocMaxKeywords...) {
		return "max"
	}
	if containsAny(lower, ocHardKeywordsByLane[NormalizeLane(lane)]...) {
		return "high"
	}
	return OpenCodeVariantForLane(lane)
}

// OpenCodeModelForLane returns the OpenCode main-loop model reference for a
// lane/task (ADR-0025 §2, directive B): the LANE determines the MODEL, not
// just the effort variant. Light mechanical lanes ride the small_model
// (openrouter/deepseek/deepseek-v4.1-flash); coordinators stay on DeepSeek V4.1 Flash
// at #low; heavy coding keywords escalate the coder lane to GLM 5.2
// (a model switch, replacing the effort step on the same id); the reviewer
// lane keeps DeepSeek V4.1 Flash and escalates effort (#low/#high/#max). Model
// ids are verified against ~/.config/opencode/opencode.jsonc and `opencode
// models`. Unknown lanes return "".
func OpenCodeModelForLane(lane, task string) string {
	variant := OpenCodeVariantForTask(lane, task)
	switch NormalizeLane(lane) {
	case "orchestrator":
		return ocFlashModel + "#low"
	case "mechanic":
		return ocSmallModel
	case "coder":
		if variant == "high" || variant == "max" {
			return ocHeavyModel
		}
		return ocFlashModel + "#low"
	case "reviewer":
		if variant == "" {
			return ""
		}
		return ocFlashModel + "#" + variant
	default:
		return ""
	}
}

// RulesBackend is the pure-Go, zero-dependency deterministic scorer (ADR-0025 §3).
type RulesBackend struct{}

// Name returns "rules".
func (r *RulesBackend) Name() string { return BackendRules }

// Route scores lane and task text with keyword/shape rules in sub-millisecond time.
func (r *RulesBackend) Route(_ context.Context, lane string, task string) (Decision, error) {
	spec, ok := LookupLane(lane)
	if !ok {
		return Decision{}, fmt.Errorf("%w: %q", ErrUnknownLane, lane)
	}

	model := spec.DefaultModels[0]
	reason := fmt.Sprintf("default %s tier on primary %s", spec.Lane, spec.PrimaryHarness)

	lower := strings.ToLower(task)
	if lower != "" {
		switch spec.Lane {
		case "orchestrator":
			// Three-step ladder (ADR-0025 §2, amended 2026-12-25):
			// planning/research keywords escalate Helium Medium -> Helium High;
			// fleet-scale pressure keywords escalate to Orchestrator (Neon).
			if containsAny(lower, ocMaxKeywords...) {
				model = spec.DefaultModels[2]
				reason = fmt.Sprintf("pressure orchestrator task matched neon tier on primary %s", spec.PrimaryHarness)
			} else if containsAny(lower, ocHardKeywordsByLane["orchestrator"]...) {
				model = spec.DefaultModels[1]
				reason = fmt.Sprintf("complex orchestrator task matched helium high tier on primary %s", spec.PrimaryHarness)
			}
		case "coder":
			if containsAny(lower, "architect", "refactor", "concurrency", "migration", "multi-file", "redesign", "complex") {
				model = spec.DefaultModels[1]
				reason = fmt.Sprintf("complex coder task matched neon tier on primary %s", spec.PrimaryHarness)
			}
		case "mechanic":
			if containsAny(lower, "typo", "trivial", "format", "rename", "lint", "bump", "simple", "docstring") {
				model = spec.DefaultModels[1]
				reason = fmt.Sprintf("simple mechanic task matched low helium tier on primary %s", spec.PrimaryHarness)
			}
		case "reviewer":
			if containsAny(lower, "security", "audit", "deep", "thorough", "threat", "architect") {
				model = spec.DefaultModels[1]
				reason = fmt.Sprintf("deep reviewer task matched neon high tier on primary %s", spec.PrimaryHarness)
			}
		}
	}

	return Decision{
		Harness:    spec.PrimaryHarness,
		Model:      model,
		Confidence: 1.0,
		Reason:     reason,
	}, nil
}

// LocalBackend queries an optional self-hosted loopback HTTP classifier with a
// strict 200ms timeout and zero retries (ADR-0025 §3).
type LocalBackend struct {
	URL           string
	Client        *http.Client
	MinConfidence float64
}

type localRequestPayload struct {
	Lane string `json:"lane"`
	Task string `json:"task,omitempty"`
}

type localResponsePayload struct {
	Harness    string   `json:"harness"`
	Model      string   `json:"model"`
	Confidence *float64 `json:"confidence,omitempty"`
	Reason     string   `json:"reason,omitempty"`
}

// Name returns "local".
func (l *LocalBackend) Name() string { return BackendLocal }

// ValidateLoopbackURL rejects any URL whose host is not loopback (127.0.0.1,
// localhost, or ::1). No network call is made.
func ValidateLoopbackURL(rawURL string) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawURL)
	u, err := url.Parse(trimmed)
	if err != nil {
		return nil, fmt.Errorf("invalid local router URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("%w: unsupported scheme %q", ErrNonLoopbackURL, u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return nil, fmt.Errorf("%w: empty host", ErrNonLoopbackURL)
	}
	if strings.EqualFold(host, "localhost") {
		return u, nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return u, nil
	}
	return nil, fmt.Errorf("%w: host %q", ErrNonLoopbackURL, host)
}

func (l *LocalBackend) httpClient() *http.Client {
	client := &http.Client{
		Timeout: LocalTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if l.Client != nil {
		copied := *l.Client
		if copied.Timeout == 0 || copied.Timeout > LocalTimeout {
			copied.Timeout = LocalTimeout
		}
		if copied.CheckRedirect == nil {
			copied.CheckRedirect = client.CheckRedirect
		}
		return &copied
	}
	return client
}

// Route sends a single POST request with a strict 200ms timeout and zero retries.
func (l *LocalBackend) Route(ctx context.Context, lane string, task string) (Decision, error) {
	u, err := ValidateLoopbackURL(l.URL)
	if err != nil {
		return Decision{}, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, LocalTimeout)
	defer cancel()

	body, err := json.Marshal(localRequestPayload{Lane: NormalizeLane(lane), Task: task})
	if err != nil {
		return Decision{}, fmt.Errorf("marshal local router request: %w", err)
	}

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return Decision{}, fmt.Errorf("build local router request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := l.httpClient().Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return Decision{}, fmt.Errorf("local router timeout after %s", LocalTimeout)
		}
		return Decision{}, fmt.Errorf("local router request failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Decision{}, fmt.Errorf("local router returned HTTP %d", resp.StatusCode)
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return Decision{}, fmt.Errorf("read local router response: %w", err)
	}

	var parsed localResponsePayload
	if err := json.Unmarshal(data, &parsed); err != nil {
		return Decision{}, fmt.Errorf("invalid local router JSON: %w", err)
	}
	if strings.TrimSpace(parsed.Harness) == "" {
		return Decision{}, errors.New("invalid local router JSON: missing harness")
	}

	minConf := l.MinConfidence
	if minConf <= 0 {
		minConf = DefaultMinConfidence
	}
	conf := 1.0
	if parsed.Confidence != nil {
		conf = *parsed.Confidence
		if conf < minConf {
			return Decision{}, fmt.Errorf("local router low confidence %.2f < %.2f", conf, minConf)
		}
	}

	reason := strings.TrimSpace(parsed.Reason)
	if reason == "" {
		reason = "routed by local loopback classifier"
	}

	return Decision{
		Harness:    NormalizeHarness(parsed.Harness),
		Model:      strings.TrimSpace(parsed.Model),
		Confidence: conf,
		Reason:     reason,
	}, nil
}

// ProbeLocal reports the three-state status (ok, absent, broken) of the
// optional self-hosted local classifier for `fleet doctor`.
func ProbeLocal(rawURL string) ProbeResult {
	return ProbeLocalWithClient(rawURL, nil)
}

// ProbeLocalWithClient is like ProbeLocal with an optional *http.Client for tests.
func ProbeLocalWithClient(rawURL string, client *http.Client) ProbeResult {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ProbeResult{
			Status: StatusAbsent,
			Reason: "FLEET_ROUTER_LOCAL_URL is unset; built-in rules backend active",
		}
	}

	start := time.Now()
	u, err := ValidateLoopbackURL(trimmed)
	if err != nil {
		return ProbeResult{
			Status:    StatusBroken,
			URL:       trimmed,
			LatencyMS: elapsedMS(start),
			Reason:    err.Error(),
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), LocalTimeout)
	defer cancel()

	lb := &LocalBackend{URL: u.String(), Client: client}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return ProbeResult{
			Status:    StatusBroken,
			URL:       trimmed,
			LatencyMS: elapsedMS(start),
			Reason:    err.Error(),
		}
	}

	resp, err := lb.httpClient().Do(req)
	if err != nil {
		reason := err.Error()
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = fmt.Sprintf("timeout after %s", LocalTimeout)
		}
		return ProbeResult{
			Status:    StatusBroken,
			URL:       trimmed,
			LatencyMS: elapsedMS(start),
			Reason:    reason,
		}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ProbeResult{
			Status:    StatusBroken,
			URL:       trimmed,
			LatencyMS: elapsedMS(start),
			Reason:    fmt.Sprintf("HTTP %d", resp.StatusCode),
		}
	}

	return ProbeResult{
		Status:    StatusOK,
		URL:       trimmed,
		LatencyMS: elapsedMS(start),
		Reason:    "local classifier reachable within 200ms",
	}
}

// budgetEval carries the outcome of the ADR-0028 §3 opt-in budget heuristic
// for one Resolve decision. Inactive by default (mode off, or an empty
// snapshot map): known is false and the decision holds, so apply is a no-op
// and the result stays byte-identical to pre-0028 output.
type budgetEval struct {
	snap     quota.ProviderBudgetSnapshot
	known    bool
	decision quota.BudgetDecision
}

// newBudgetEval evaluates the heuristic for a settled harness against the
// caller-supplied snapshot cache. It is pure: no probes, no subprocesses, no
// I/O — snapshots are read from env.BudgetSnapshots only. An empty
// env.BudgetMode parses BUDGET_AWARE_HEURISTIC (unknown values are off, per
// quota.ParseBudgetMode); a nil or empty snapshot map disables the heuristic
// entirely. order is the level-6 fallback order, normalized here so snapshot
// lookups match canonical harness names.
func newBudgetEval(env Env, harness string, order []string) budgetEval {
	mode := env.BudgetMode
	if mode == "" {
		mode = quota.ParseBudgetMode(env.Getenv("BUDGET_AWARE_HEURISTIC"))
	}
	be := budgetEval{decision: quota.BudgetDecision{
		Mode:        mode,
		Action:      quota.ActionHold,
		FromHarness: harness,
		ToHarness:   harness,
	}}
	if mode != quota.BudgetModeShadow && mode != quota.BudgetModeEnforce {
		return be
	}
	if len(env.BudgetSnapshots) == 0 {
		return be
	}
	scanOrder := make([]string, 0, len(order))
	for _, h := range order {
		scanOrder = append(scanOrder, NormalizeHarness(h))
	}
	be.snap, be.known = env.BudgetSnapshots[harness]
	be.decision = quota.EvaluateBudgetSwitch(scanOrder, harness, env.BudgetSnapshots, mode)
	return be
}

// apply records the snapshot fields on a settled result and acts on the
// decision, honoring the ADR-0025 precedence stack:
//
//   - Levels 1-2 (source flag/label): the explicit choice ALWAYS wins. The
//     action is recorded on BudgetAction with a non-fatal warning appended to
//     Reason; harness and model are never touched.
//   - Levels 3-6, shadow mode: the shadow_switch action is recorded with a
//     reason hint; the selection is never mutated.
//   - Levels 3-6, enforce mode with a switch decision: the harness moves to
//     decision.ToHarness with a model re-resolved for that harness, and the
//     result is marked as a fallback carrying the heuristic's reason.
//
// BudgetProvider/BudgetProbeState/BudgetState always describe the SELECTED
// (pre-switch) harness snapshot: they record what drove the decision.
func (b budgetEval) apply(res *Result, req Request, lane, source string) {
	if b.known {
		res.BudgetProvider = b.snap.Provider
		res.BudgetProbeState = b.snap.State
		res.BudgetState = budgetLevelState(b.snap)
	}
	act := b.decision.Action
	if act != quota.ActionSwitch && act != quota.ActionShadowSwitch {
		return
	}
	switch {
	case source == SourceFlag || source == SourceLabel:
		res.BudgetAction = act
		res.Reason += "; budget warning: " + b.decision.Reason
	case act == quota.ActionShadowSwitch:
		res.BudgetAction = act
		res.Reason += "; budget hint: " + b.decision.Reason
	default:
		res.Harness = NormalizeHarness(b.decision.ToHarness)
		res.Model = budgetSwitchModel(res.Harness, lane, req.Task)
		res.Fallback = true
		res.FallbackReason = b.decision.Reason
		res.BudgetAction = quota.ActionSwitch
	}
}

// budgetLevelState maps an ok probe snapshot onto the ok/low/exhausted ladder
// (ADR-0028 §2 thresholds). A non-ok probe yields "": the fraction of an
// absent/broken/unknown probe is not a budget level, and a diagnostic must
// separate absent from ok.
func budgetLevelState(snap quota.ProviderBudgetSnapshot) string {
	if snap.State != quota.StateOK {
		return ""
	}
	switch {
	case snap.RemainingFraction <= quota.FailoverThreshold:
		return "exhausted"
	case snap.RemainingFraction <= quota.HandbackThreshold:
		return "low"
	default:
		return "ok"
	}
}

// budgetSwitchModel re-resolves the model for a budget-switched harness: an
// opencode target rides the lane's oc ladder, any other harness takes the
// lane's default tier so one harness's model string never leaks onto another.
func budgetSwitchModel(harness, lane, task string) string {
	if NormalizeHarness(harness) == "opencode" {
		if m := OpenCodeModelForLane(lane, task); m != "" {
			return m
		}
	}
	if spec, ok := LookupLane(lane); ok && len(spec.DefaultModels) > 0 {
		return spec.DefaultModels[0]
	}
	return ""
}

// Resolve executes the strictly mechanical 6-level ADR-0025 precedence stack:
//  1. Explicit CLI flags (--harness, --model, --lane) -> source="flag"
//  2. Terminal labels (fleet.harness, fleet.model, fleet.lane) -> source="label"
//  3. Config file (LANE_<UPPER_SHORT_LANE>_HARNESS/_MODEL, DEFAULT_HARNESS/_MODEL) -> source="config"
//  4. Env vars (HERDR_HARNESS, HERDR_MODEL) -> source="env"
//  5. internal/router (rules default, optional loopback local HTTP classifier) -> source="router"
//  6. HARNESS_ORDER / HERDR_HARNESS_ORDER PATH fallback -> source="fallback"
func Resolve(ctx context.Context, req Request, env Env) (Result, error) {
	env.fillDefaults()
	start := env.Now()

	// Load terminal labels (level 2).
	labels := env.Labels
	if labels == nil && env.GetLabels != nil {
		if termID := env.Getenv("HC_TERMINAL_ID"); termID != "" {
			if fetched, err := env.GetLabels(ctx, termID); err == nil {
				labels = fetched
			}
		}
	}
	lblHarness := strings.TrimSpace(labels["fleet.harness"])
	lblModel := strings.TrimSpace(labels["fleet.model"])
	lblLane := strings.TrimSpace(labels["fleet.lane"])

	reqLaneNorm := NormalizeLane(req.Lane)
	lblLaneNorm := NormalizeLane(lblLane)
	// ADR-0029 P0-3: when the request explicitly targets a different lane
	// than the caller terminal's own fleet.lane label (e.g., an orchestrator
	// probing `fleet route --lane mechanic`), ignore the caller's
	// fleet.harness and fleet.model labels so Level 2 never over-provisions
	// the target lane. An unlabeled caller (no fleet.lane) keeps Level-2
	// behavior, and same-lane requests keep their own labels.
	if reqLaneNorm != "" && lblLaneNorm != "" && reqLaneNorm != lblLaneNorm {
		lblHarness = ""
		lblModel = ""
	}

	lane := NormalizeLane(firstNonEmpty(req.Lane, lblLane))
	if _, ok := LookupLane(lane); !ok {
		return Result{}, fmt.Errorf("%w: %q", ErrUnknownLane, lane)
	}

	// Load config (level 3).
	cfg := env.Config
	if cfg == nil {
		cfgPath := env.ConfigPath
		if cfgPath == "" {
			cfgPath = config.ConfigFile(env.Getenv)
		}
		var err error
		cfg, err = config.Load(cfgPath)
		if err != nil {
			return Result{}, fmt.Errorf("load config: %w", err)
		}
	}

	// Harness fallback order (level 6) doubles as the ADR-0028 §3 heuristic's
	// scan order: config HARNESS_ORDER, else HERDR_HARNESS_ORDER, else the
	// canonical default.
	order := cfg.HarnessOrder()
	if len(order) == 0 {
		if envOrder := strings.Fields(env.Getenv("HERDR_HARNESS_ORDER")); len(envOrder) > 0 {
			order = envOrder
		} else {
			order = DefaultHarnessOrder
		}
	}

	// Determine harness from levels 1..4.
	type candidate struct {
		val    string
		source string
		reason string
	}
	harnessCandidates := []candidate{
		{strings.TrimSpace(req.Harness), SourceFlag, "explicit --harness flag"},
		{lblHarness, SourceLabel, "terminal label fleet.harness"},
		{strings.TrimSpace(cfg.LaneHarness(lane)), SourceConfig, fmt.Sprintf("config LANE_%s_HARNESS", config.LaneKey(lane))},
		{strings.TrimSpace(cfg.DefaultHarness()), SourceConfig, "config DEFAULT_HARNESS"},
		{strings.TrimSpace(env.Getenv("HERDR_HARNESS")), SourceEnv, "env HERDR_HARNESS"},
	}

	var harness, source, reason string
	for _, c := range harnessCandidates {
		if c.val != "" {
			harness = NormalizeHarness(c.val)
			source = c.source
			reason = c.reason
			break
		}
	}

	// Determine model from levels 1..4.
	modelCandidates := []candidate{
		{strings.TrimSpace(req.Model), SourceFlag, "explicit --model flag"},
		{lblModel, SourceLabel, "terminal label fleet.model"},
		{strings.TrimSpace(cfg.LaneModel(lane)), SourceConfig, fmt.Sprintf("config LANE_%s_MODEL", config.LaneKey(lane))},
		{strings.TrimSpace(cfg.DefaultModel()), SourceConfig, "config DEFAULT_MODEL"},
		{strings.TrimSpace(env.Getenv("HERDR_MODEL")), SourceEnv, "env HERDR_MODEL"},
	}

	var model string
	for _, c := range modelCandidates {
		if c.val != "" {
			model = c.val
			break
		}
	}

	rules := &RulesBackend{}
	backend := BackendRules
	fallback := false
	fallbackReason := ""

	// Levels 1..4 settled the harness. Fill default model from rules only if
	// still empty; an opencode harness resolves the oc effort ladder instead
	// of the agy Gemini tier strings.
	if harness != "" {
		if model == "" {
			if NormalizeHarness(harness) == "opencode" {
				model = OpenCodeModelForLane(lane, req.Task)
			}
			if model == "" {
				if d, err := rules.Route(ctx, lane, req.Task); err == nil {
					model = d.Model
				}
			}
		}
		res := Result{
			Lane:     lane,
			Harness:  harness,
			Model:    model,
			Source:   source,
			Backend:  backend,
			Fallback: false,
			Reason:   reason,
		}
		// ADR-0028 §3: opt-in budget heuristic (pure, cache-fed; a no-op when
		// off). Levels 1-2 always win; levels 3-4 may switch in enforce mode.
		newBudgetEval(env, harness, order).apply(&res, req, lane, source)
		res.LatencyMS = env.Now().Sub(start).Seconds() * 1000.0
		return res, nil
	}

	// Level 5: internal/router (optional loopback local HTTP classifier, else rules).
	var decision Decision
	localURL := strings.TrimSpace(env.Getenv("FLEET_ROUTER_LOCAL_URL"))
	if localURL != "" {
		lb := &LocalBackend{URL: localURL, Client: env.HTTPClient}
		d, err := lb.Route(ctx, lane, req.Task)
		if err == nil {
			decision = d
			backend = BackendLocal
		} else {
			fallback = true
			fallbackReason = err.Error()
			decision, err = rules.Route(ctx, lane, req.Task)
			if err != nil {
				return Result{}, err
			}
			backend = BackendRules
		}
	} else {
		var err error
		decision, err = rules.Route(ctx, lane, req.Task)
		if err != nil {
			return Result{}, err
		}
		backend = BackendRules
	}

	// Ensure the routed harness is available on PATH; otherwise Level 6 fallback.
	if _, err := env.LookPath(decision.Harness); err == nil {
		if model == "" {
			if NormalizeHarness(decision.Harness) == "opencode" && backend == BackendRules {
				// The rules backend only emits agy tier strings; an
				// opencode harness resolves the oc effort ladder instead.
				model = OpenCodeModelForLane(lane, req.Task)
			} else {
				model = decision.Model
			}
		}
		res := Result{
			Lane:           lane,
			Harness:        decision.Harness,
			Model:          model,
			Source:         SourceRouter,
			Backend:        backend,
			Fallback:       fallback,
			FallbackReason: fallbackReason,
			Reason:         decision.Reason,
		}
		// ADR-0028 §3: level 5 may switch in enforce mode.
		newBudgetEval(env, decision.Harness, order).apply(&res, req, lane, SourceRouter)
		res.LatencyMS = env.Now().Sub(start).Seconds() * 1000.0
		return res, nil
	}

	// Level 6: HARNESS_ORDER / HERDR_HARNESS_ORDER PATH fallback.
	for _, cand := range order {
		norm := NormalizeHarness(cand)
		if _, err := env.LookPath(norm); err == nil {
			if model == "" {
				model = defaultFallbackModel(norm, decision.Harness, decision.Model, lane, req.Task)
			}
			res := Result{
				Lane:           lane,
				Harness:        norm,
				Model:          model,
				Source:         SourceFallback,
				Backend:        backend,
				Fallback:       fallback,
				FallbackReason: fallbackReason,
				Reason:         fmt.Sprintf("routed harness %s unavailable on PATH; fell back to %s via HARNESS_ORDER", decision.Harness, norm),
			}
			// ADR-0028 §3: level 6 may switch in enforce mode.
			newBudgetEval(env, norm, order).apply(&res, req, lane, SourceFallback)
			res.LatencyMS = env.Now().Sub(start).Seconds() * 1000.0
			return res, nil
		}
	}

	return Result{}, fmt.Errorf("no harness found on PATH (searched: %s)", strings.Join(order, " "))
}

// defaultFallbackModel resolves the default model for a level-6 HARNESS_ORDER
// fallback rung so a model string from one harness (e.g. agy's Gemini tier)
// never leaks onto another harness.
func defaultFallbackModel(norm, decisionHarness, decisionModel, lane, task string) string {
	if norm == NormalizeHarness(decisionHarness) {
		return decisionModel
	}
	if norm == "opencode" {
		return OpenCodeModelForLane(lane, task)
	}
	return ""
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func elapsedMS(start time.Time) float64 {
	return time.Since(start).Seconds() * 1000.0
}

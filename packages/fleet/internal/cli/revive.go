package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/hc"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/telemetry"
)

const usageRevive = "usage: fleet revive <lineage> [--dry-run] [--json]"

type reviveOptions struct {
	lineage string
	dryRun  bool
	jsonOut bool
}

type reviveRecord struct {
	DryRun      bool   `json:"dry_run,omitempty"`
	Lineage     string `json:"lineage"`
	PrevAddress string `json:"prev_address,omitempty"`
	NewAddress  string `json:"new_address,omitempty"`
	Name        string `json:"name"`
	Gen         int    `json:"gen"`
	Lane        string `json:"lane"`
	Parent      string `json:"parent,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Space       string `json:"space,omitempty"`
	Harness     string `json:"harness,omitempty"`
	Model       string `json:"model,omitempty"`
	Worktree    string `json:"worktree,omitempty"`
	Cwd         string `json:"cwd,omitempty"`
	Reason      string `json:"reason"`
	TaskSent    string `json:"task_sent,omitempty"`
	Status      string `json:"status,omitempty"`
}

func parseReviveArgs(args []string) (reviveOptions, error) {
	var opts reviveOptions
	for _, arg := range args {
		switch arg {
		case "--dry-run":
			opts.dryRun = true
		case "--json":
			opts.jsonOut = true
		default:
			if strings.HasPrefix(arg, "-") {
				return reviveOptions{}, fmt.Errorf("unknown flag %q", arg)
			}
			if opts.lineage != "" {
				return reviveOptions{}, fmt.Errorf("unexpected extra argument %q", arg)
			}
			opts.lineage = strings.TrimSpace(arg)
		}
	}
	if opts.lineage == "" {
		return reviveOptions{}, errors.New("lineage argument required")
	}
	return opts, nil
}

// cmdRevive resumes a closed local lineage in a fresh tab (ADR-0016 §7).
// It refuses fail-closed when the lineage is already live, absent, or
// unverifiable, increments the generation, reuses prior metadata when
// available, and reports revive_unconfirmed if readiness cannot be confirmed.
func cmdRevive(ctx context.Context, args []string, deps Deps) int {
	if hasHelpFlag(args) {
		return printSubHelp(deps.Stdout, usageRevive)
	}
	opts, err := parseReviveArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: revive: %v\n", err)
		return 2
	}
	lineageID, err := lineage.SanitizeID(opts.lineage)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: revive: %v\n", err)
		return 2
	}

	cfg, err := config.Load(config.ConfigFile(deps.Getenv))
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: revive: %v\n", err)
		return 1
	}

	stateDir := config.StateDir(deps.Getenv)

	liveTerms, err := deps.Client.List(ctx, false)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "revive: refused: lineage %s state unknown (cannot list live terminals: %v)\n", lineageID, err)
		return 1
	}
	retired, _ := lineage.RetiredAddresses(stateDir, lineageID)
	for _, t := range liveTerms {
		if t.Address != "" && retired[t.Address] {
			continue
		}
		otherLin := t.Labels["fleet.lineage"]
		if otherLin == "" && isFleetName(t.Name) {
			if detail, _, getErr := deps.Client.Get(ctx, t.Address); getErr == nil {
				otherLin = detail.Labels["fleet.lineage"]
			}
		}
		if otherLin == lineageID {
			_, _ = fmt.Fprintf(
				deps.Stderr,
				"revive: refused: lineage %s is already live (%s %s)\n",
				lineageID,
				dashOr(t.Name),
				dashOr(t.Address),
			)
			return 3
		}
	}

	entries, err := lineage.ReadHistory(stateDir, lineageID)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "revive: refused: lineage %s state unknown (cannot read history: %v)\n", lineageID, err)
		return 1
	}
	if len(entries) == 0 {
		_, _ = fmt.Fprintf(deps.Stderr, "revive: refused: lineage %s is absent (no recorded history found)\n", lineageID)
		return 3
	}

	last := entries[len(entries)-1]
	prevAddr := strings.TrimSpace(last.NewAddress)
	if prevAddr == "" {
		prevAddr = strings.TrimSpace(last.OldAddress)
	}
	wtPath := ""
	for i := len(entries) - 1; i >= 0; i-- {
		if wt := strings.TrimSpace(entries[i].Worktree); wt != "" {
			wtPath = wt
			break
		}
	}

	// Best-effort lookup of the prior terminal record to reuse lane, harness,
	// model, cwd, parent lineage, scope, space, and generation metadata.
	var priorTerm hc.Terminal
	hasPrior := false
	if prevAddr != "" {
		if t, _, getErr := deps.Client.Get(ctx, prevAddr); getErr == nil {
			priorTerm = t
			hasPrior = true
		}
	}
	if !hasPrior {
		if allTerms, listErr := deps.Client.List(ctx, true); listErr == nil {
			for i := len(allTerms) - 1; i >= 0; i-- {
				t := allTerms[i]
				if (prevAddr != "" && t.Address == prevAddr) || t.Labels["fleet.lineage"] == lineageID {
					priorTerm = t
					hasPrior = true
					break
				}
			}
		}
	}

	lane := defaultLane
	harness := ""
	model := ""
	parentLineage := ""
	scope := ""
	space := ""
	cwd := ""
	priorGen := 0
	hasPriorGen := false

	if hasPrior {
		if v := strings.TrimSpace(priorTerm.Labels["fleet.lane"]); v != "" {
			lane = v
		} else if v := strings.TrimSpace(priorTerm.Template); v != "" {
			lane = v
		}
		harness = strings.TrimSpace(priorTerm.Labels["fleet.harness"])
		if harness == "" {
			harness = telemetry.InferHarness(priorTerm)
		}
		model = strings.TrimSpace(priorTerm.Labels["fleet.model"])
		parentLineage = strings.TrimSpace(priorTerm.Labels["fleet.parent_lineage"])
		scope = strings.TrimSpace(priorTerm.Labels["fleet.scope"])
		space = strings.TrimSpace(priorTerm.Labels["herdr.space"])
		cwd = strings.TrimSpace(priorTerm.Cwd)
		if wtPath == "" {
			wtPath = strings.TrimSpace(priorTerm.Labels["fleet.worktree"])
		}
		if n, convErr := strconv.Atoi(strings.TrimSpace(priorTerm.Labels["fleet.gen"])); convErr == nil && n >= 0 {
			priorGen = n
			hasPriorGen = true
		}
	}
	if cwd == "" {
		cwd = wtPath
	}

	nextGen := len(entries)
	if hasPriorGen && priorGen+1 > nextGen {
		nextGen = priorGen + 1
	}

	shortLane := strings.TrimPrefix(lane, "fleet-")
	repName := nextName(nextGen, shortLane, liveTerms, nil)

	if opts.dryRun {
		rec := reviveRecord{
			DryRun:      true,
			Lineage:     lineageID,
			PrevAddress: prevAddr,
			Name:        repName,
			Gen:         nextGen,
			Lane:        lane,
			Parent:      parentLineage,
			Scope:       scope,
			Space:       space,
			Harness:     harness,
			Model:       model,
			Worktree:    wtPath,
			Cwd:         cwd,
			Reason:      "revive",
		}
		if opts.jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(rec)
			return 0
		}
		_, _ = fmt.Fprintf(
			deps.Stdout,
			"[dry-run] would revive lineage=%s prev=%s name=%s gen=%d lane=%s harness=%s model=%s cwd=%s\n",
			lineageID,
			dashOr(prevAddr),
			repName,
			nextGen,
			lane,
			dashOr(harness),
			dashOr(model),
			dashOr(cwd),
		)
		return 0
	}

	unlock, err := lineage.Lock(stateDir, lineageID)
	if err != nil {
		if errors.Is(err, lineage.ErrLocked) {
			_, _ = fmt.Fprintf(deps.Stderr, "revive: refused: lineage %s is already locked by another respawn\n", lineageID)
			return 3
		}
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: revive: %v\n", err)
		return 1
	}
	defer unlock()

	if wtPath != "" {
		attached, attachErr := deps.WorktreeAttach(ctx, wtPath)
		if attachErr != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: revive: %v\n", attachErr)
			return 1
		}
		wtPath = attached
		if cwd == "" || filepath.Clean(cwd) == attached {
			cwd = attached
		}
	}

	unreadMail := 0
	if msgs, mailErr := mail.Inbox(stateDir, lineageID, true); mailErr == nil {
		unreadMail = len(msgs)
	}
	handoffBody := buildCycleBrief(ctx, lineageID, "", cwd, nil, unreadMail, deps)

	labels := []string{
		"fleet=1",
		fmt.Sprintf("fleet.gen=%d", nextGen),
		"fleet.lane=" + lane,
		"fleet.lineage=" + lineageID,
	}
	if parentLineage != "" {
		labels = append(labels, "fleet.parent_lineage="+parentLineage)
	}
	if scope != "" {
		labels = append(labels, "fleet.scope="+scope)
	}
	if harness != "" {
		labels = append(labels, "fleet.harness="+harness)
	}
	if model != "" {
		labels = append(labels, "fleet.model="+model)
	}
	if wtPath != "" {
		labels = append(labels, "fleet.worktree="+wtPath)
	}
	if space != "" {
		labels = append(labels, "herdr.space="+space)
	}

	taskFull := handoffBody + "\n\n" + reportLine
	newTerm, err := runManagedTemplate(ctx, hc.RunOptions{
		Name:          repName,
		Cwd:           cwd,
		NoParent:      true,
		OutliveParent: true,
		Labels:        labels,
		Template:      lane,
		Task:          taskFull,
	}, harness, deps)
	if err != nil {
		_, _ = fmt.Fprintf(deps.Stderr, "fleet: revive: %v\n", err)
		return 1
	}
	if newTerm.Address == "" {
		_, _ = fmt.Fprintln(deps.Stderr, "fleet: revive: hc run returned no terminal address")
		return 1
	}

	sent, ok := finishManagedLaunch(ctx, newTerm, harness, cfg, handoffBody, taskFull, deps)
	if !ok {
		if opts.jsonOut {
			_ = json.NewEncoder(deps.Stdout).Encode(reviveRecord{
				Lineage:     lineageID,
				PrevAddress: prevAddr,
				NewAddress:  newTerm.Address,
				Name:        repName,
				Gen:         nextGen,
				Lane:        lane,
				Harness:     harness,
				Model:       model,
				Worktree:    wtPath,
				Cwd:         cwd,
				Reason:      "revive",
				Status:      "revive_unconfirmed",
			})
		}
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"revive_unconfirmed: %s (%s) lineage=%s gen=%d did not confirm readiness; inspect with fleet read %s\n",
			repName,
			newTerm.Address,
			lineageID,
			nextGen,
			newTerm.Address,
		)
		return 4
	}

	entry := lineage.CycleEntry{
		OldAddress: prevAddr,
		NewAddress: newTerm.Address,
		Reason:     "revive",
		Timestamp:  time.Now().UTC().Format(time.RFC3339),
		Worktree:   wtPath,
	}
	if err := lineage.RecordCycle(stateDir, lineageID, entry); err != nil {
		_, _ = fmt.Fprintf(
			deps.Stderr,
			"fleet: revive: %v (warning: replacement %s (%s) IS already live)\n",
			err,
			repName,
			newTerm.Address,
		)
		return 1
	}

	rec := reviveRecord{
		Lineage:     lineageID,
		PrevAddress: prevAddr,
		NewAddress:  newTerm.Address,
		Name:        repName,
		Gen:         nextGen,
		Lane:        lane,
		Parent:      parentLineage,
		Scope:       scope,
		Space:       space,
		Harness:     harness,
		Model:       model,
		Worktree:    wtPath,
		Cwd:         cwd,
		Reason:      "revive",
		TaskSent:    sent,
		Status:      "ok",
	}
	if opts.jsonOut {
		_ = json.NewEncoder(deps.Stdout).Encode(rec)
		return 0
	}
	_, _ = fmt.Fprintf(
		deps.Stdout,
		"revived %s (%s) lineage=%s gen=%d lane=%s harness=%s model=%s prev=%s\n",
		repName,
		newTerm.Address,
		lineageID,
		nextGen,
		lane,
		dashOr(harness),
		dashOr(model),
		dashOr(prevAddr),
	)
	return 0
}

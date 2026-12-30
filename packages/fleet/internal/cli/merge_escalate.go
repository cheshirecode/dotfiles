package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/cheshirecode/fleet/internal/config"
	"github.com/cheshirecode/fleet/internal/lineage"
	"github.com/cheshirecode/fleet/internal/mail"
	"github.com/cheshirecode/fleet/internal/merge"
	"github.com/cheshirecode/fleet/internal/station"
)

const mergeEscalationFrom = "fleet-merge"

// resolveMergeNotifyLineage returns the explicit --notify lineage, falling back
// to FLEET_NOTIFY_LINEAGE and then HERDR_FLEET_NOTIFY_LINEAGE. An empty return
// disables escalation mail completely.
func resolveMergeNotifyLineage(explicit string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if getenv == nil {
		return ""
	}
	if v := strings.TrimSpace(getenv("FLEET_NOTIFY_LINEAGE")); v != "" {
		return v
	}
	return strings.TrimSpace(getenv("HERDR_FLEET_NOTIFY_LINEAGE"))
}

// resolveMergeSpace returns the explicit --space name or derives a namespace
// from the repository directory basename.
func resolveMergeSpace(repoDir, explicit string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	base := filepath.Base(filepath.Clean(repoDir))
	if base == "" || base == "." || base == string(filepath.Separator) {
		return "default"
	}
	return base
}

func formatMergeEscalationBody(space string, iso merge.IsolatedItem) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[merge-escalate][%s] branch=%s status=%s", space, iso.Branch, iso.Status)
	if iso.ID != "" {
		fmt.Fprintf(&b, " id=%s", iso.ID)
	}
	if iso.CardID != "" {
		fmt.Fprintf(&b, " card_id=%s", iso.CardID)
	}
	if iso.BaseSHA != "" {
		fmt.Fprintf(&b, "\nbase_sha: %s", iso.BaseSHA)
	}
	if iso.Worktree != "" {
		fmt.Fprintf(&b, "\nworktree: %s", iso.Worktree)
	}
	if iso.CheckCmd != "" {
		fmt.Fprintf(&b, "\ncheck_cmd: %s", iso.CheckCmd)
	}
	if iso.ExitCode != nil {
		fmt.Fprintf(&b, "\nexit_code: %d", *iso.ExitCode)
	}
	if len(iso.ConflictFiles) > 0 {
		fmt.Fprintf(&b, "\nconflict_files: %s", strings.Join(iso.ConflictFiles, ", "))
	}
	outputTail := ""
	if iso.Escalation != nil && strings.TrimSpace(iso.Escalation.OutputTail) != "" {
		outputTail = iso.Escalation.OutputTail
	} else if strings.TrimSpace(iso.StderrTail) != "" {
		outputTail = iso.StderrTail
	} else if strings.TrimSpace(iso.StdoutTail) != "" {
		outputTail = iso.StdoutTail
	} else if strings.TrimSpace(iso.Detail) != "" {
		outputTail = strings.TrimSpace(iso.Detail)
	}
	if outputTail != "" {
		fmt.Fprintf(&b, "\noutput_tail:\n%s", outputTail)
	}
	if iso.Escalation != nil && strings.TrimSpace(iso.Escalation.SuggestedPrompt) != "" {
		fmt.Fprintf(&b, "\nsuggested_prompt: %s", iso.Escalation.SuggestedPrompt)
	}
	return b.String()
}

func sendMergeEscalationMail(ctx context.Context, toLineage, space string, iso merge.IsolatedItem, deps Deps) error {
	cleanID, err := lineage.SanitizeID(toLineage)
	if err != nil {
		return err
	}
	body := formatMergeEscalationBody(space, iso)
	client := station.NewClient(station.SocketPath(deps.Getenv))
	_, err = client.SendMail(ctx, station.SendMailRequest{
		From: mergeEscalationFrom,
		To:   cleanID,
		Kind: "ask",
		Body: body,
	})
	if err == nil {
		return nil
	}
	if !errors.Is(err, station.ErrUnavailable) {
		return err
	}
	_, appendErr := mail.Append(config.StateDir(deps.Getenv), cleanID, mail.Message{
		From: mergeEscalationFrom,
		To:   cleanID,
		Kind: "ask",
		Body: body,
	})
	if appendErr == nil {
		notifyMailBestEffort(ctx, client)
	}
	return appendErr
}

func escalateIsolatedItems(ctx context.Context, toLineage, space string, isolated []merge.IsolatedItem, deps Deps) {
	if strings.TrimSpace(toLineage) == "" || len(isolated) == 0 {
		return
	}
	for _, iso := range isolated {
		if iso.Status != merge.StatusFailed && iso.Status != merge.StatusConflicted {
			continue
		}
		if err := sendMergeEscalationMail(ctx, toLineage, space, iso, deps); err != nil {
			_, _ = fmt.Fprintf(deps.Stderr, "fleet: merge run: escalation mail failed for %s (%s): %v\n", iso.Branch, toLineage, err)
		}
	}
}

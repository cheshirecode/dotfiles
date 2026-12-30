package mail

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// DefaultAskCoalesce is the micro-debounce window for urgent ask/blocked
	// messages (ADR-0029 Pillar A).
	DefaultAskCoalesce = 250 * time.Millisecond
	// DefaultBurstCoalesce is the coalescing window for burst status/done/
	// progress messages (ADR-0029 Pillar A).
	DefaultBurstCoalesce = 2500 * time.Millisecond
	// MaxDigestBytes caps the total rendered size of a coalesced digest.
	MaxDigestBytes = 1024

	digestPointer      = "fleet mail inbox --unread --text"
	digestMaxPreviews  = 5
	digestPreviewBytes = 120
	digestMaxSenders   = 5
)

// CoalesceWindow returns the debounce/coalescing duration for a message kind.
// Urgent kinds ("ask", "blocked") use DefaultAskCoalesce (250ms); all other
// burst kinds use DefaultBurstCoalesce (2.5s).
func CoalesceWindow(kind string) time.Duration {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "ask", "blocked":
		return DefaultAskCoalesce
	default:
		return DefaultBurstCoalesce
	}
}

type digestGroup struct {
	from  string
	kind  string
	body  string
	count int
}

// FormatDigest collapses msgs into a compact, bounded (<= MaxDigestBytes)
// digest naming fleet mail inbox --unread --text. Duplicate (from, kind, body)
// entries are folded with (xN), and up to digestMaxPreviews single-line
// previews are included while space remains.
func FormatDigest(msgs []Message) string {
	if len(msgs) == 0 {
		return ""
	}

	kindCounts := map[string]int{}
	senderSeen := map[string]bool{}
	senders := []string{}
	groupIdx := map[string]int{}
	groups := make([]digestGroup, 0, len(msgs))

	for _, m := range msgs {
		kind := strings.TrimSpace(m.Kind)
		if kind == "" {
			kind = "note"
		}
		kindCounts[kind]++

		from := strings.TrimSpace(m.From)
		if from == "" {
			from = "unknown"
		}
		if !senderSeen[from] {
			senderSeen[from] = true
			senders = append(senders, from)
		}

		body := compactOneLine(m.Body)
		key := from + "\x00" + kind + "\x00" + body
		if idx, ok := groupIdx[key]; ok {
			groups[idx].count++
			continue
		}
		groupIdx[key] = len(groups)
		groups = append(groups, digestGroup{
			from:  from,
			kind:  kind,
			body:  body,
			count: 1,
		})
	}

	kindsPart := formatKindCounts(kindCounts)
	sendersPart := formatSenderList(senders)

	header := fmt.Sprintf("[fleet-mail digest: %d unread (%s) from %s — run %s]",
		len(msgs), kindsPart, sendersPart, digestPointer)
	if len(header) > MaxDigestBytes {
		header = fmt.Sprintf("[fleet-mail digest: %d unread (%s) — run %s]",
			len(msgs), kindsPart, digestPointer)
	}
	if len(header) > MaxDigestBytes {
		header = fmt.Sprintf("[fleet-mail digest: %d unread — run %s]",
			len(msgs), digestPointer)
	}
	if len(header) > MaxDigestBytes {
		header = truncateUTF8Safe(header, MaxDigestBytes)
	}

	var b strings.Builder
	b.WriteString(header)

	shown := 0
	for _, g := range groups {
		if shown >= digestMaxPreviews {
			break
		}
		preview := g.body
		if len(preview) > digestPreviewBytes {
			const ellipsis = "..."
			preview = truncateUTF8Safe(preview, digestPreviewBytes-len(ellipsis)) + ellipsis
		}
		suffix := ""
		if g.count > 1 {
			suffix = fmt.Sprintf(" (x%d)", g.count)
		}
		line := fmt.Sprintf("\n- [%s] %s: %s%s", g.kind, g.from, preview, suffix)
		if b.Len()+len(line) > MaxDigestBytes {
			break
		}
		b.WriteString(line)
		shown++
	}

	out := b.String()
	if !utf8.ValidString(out) {
		return truncateUTF8Safe(out, MaxDigestBytes)
	}
	return out
}

func formatKindCounts(counts map[string]int) string {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%d %s", counts[k], k))
	}
	return strings.Join(parts, ", ")
}

func formatSenderList(senders []string) string {
	limit := digestMaxSenders
	if len(senders) < limit {
		limit = len(senders)
	}
	parts := make([]string, 0, limit)
	for i := 0; i < limit; i++ {
		s := senders[i]
		if len(s) > 32 {
			s = truncateUTF8Safe(s, 32)
		}
		parts = append(parts, s)
	}
	if len(senders) > limit {
		return fmt.Sprintf("%s +%d more", strings.Join(parts, ", "), len(senders)-limit)
	}
	return strings.Join(parts, ", ")
}

func compactOneLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

// AutoAckStalePeers marks unread messages in lineageID's mailbox as Acked=true
// under the mailbox lock when ALL of the following hold:
//   - m.From is not present (or false) in livePeers,
//   - messageTime(m) is strictly before now.Add(-maxAge), and
//   - m.Kind is not "ask".
//
// A missing or empty mailbox is a safe no-op returning (0, nil). Messages
// with unparseable CreatedAt timestamps sort to the far future via messageTime
// and are never auto-acked.
func AutoAckStalePeers(stateDir, lineageID string, livePeers map[string]bool, maxAge time.Duration, now time.Time) (int, error) {
	mboxPath, err := Path(stateDir, lineageID)
	if err != nil {
		return 0, err
	}

	// Stat before locking so a missing mailbox is a true no-op (does not
	// create mail/ or a lock file).
	if _, err := os.Stat(mboxPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("mail: stat mailbox %s: %w", mboxPath, err)
	}

	unlock, err := lockMailbox(mboxPath, true)
	if err != nil {
		return 0, err
	}
	defer unlock()

	msgs, err := readAll(mboxPath)
	if err != nil {
		return 0, err
	}
	if len(msgs) == 0 {
		return 0, nil
	}

	cutoff := now.Add(-maxAge)
	acked := 0
	for i := range msgs {
		m := &msgs[i]
		if m.Acked {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(m.Kind), "ask") {
			continue
		}
		if livePeers[m.From] {
			continue
		}
		if !messageTime(*m).Before(cutoff) {
			continue
		}
		m.Acked = true
		acked++
	}
	if acked == 0 {
		return 0, nil
	}
	if err := writeAllAtomic(mboxPath, msgs); err != nil {
		return 0, err
	}
	return acked, nil
}

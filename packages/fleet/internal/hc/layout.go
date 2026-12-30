package hc

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const herdrAppDocName = "herdr-app"

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int64  `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("jsonrpc error %d: %s", e.Code, e.Message)
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int64           `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

type docResult struct {
	Value   json.RawMessage `json:"value"`
	Version uint64          `json:"version"`
}

func (c *Client) callRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := c.nextRPCID()
	req := rpcRequest{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal %s request: %w", method, err)
	}
	payload = append(payload, '\n')

	out, err := c.callWithInput(ctx, payload, "connect")
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}

	dec := json.NewDecoder(bytes.NewReader(out))
	var lastResp *rpcResponse
	for {
		var resp rpcResponse
		if err := dec.Decode(&resp); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("parse %s response: %w", method, err)
		}
		cp := resp
		lastResp = &cp
		if resp.ID == id {
			break
		}
	}
	if lastResp == nil {
		return nil, fmt.Errorf("%s: empty response from hc connect", method)
	}
	if lastResp.Error != nil {
		return nil, fmt.Errorf("%s: %w", method, lastResp.Error)
	}
	return lastResp.Result, nil
}

// DocGet reads a named document via `hc connect` JSON-RPC doc.get.
func (c *Client) DocGet(ctx context.Context, name string) (json.RawMessage, uint64, error) {
	raw, err := c.callRPC(ctx, "doc.get", map[string]any{"name": name})
	if err != nil {
		return nil, 0, err
	}
	var res docResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, 0, fmt.Errorf("parse doc.get result: %w", err)
	}
	return res.Value, res.Version, nil
}

// DocSet writes a named document via `hc connect` JSON-RPC doc.set with optimistic concurrency version.
func (c *Client) DocSet(ctx context.Context, name string, value json.RawMessage, version uint64) (uint64, error) {
	raw, err := c.callRPC(ctx, "doc.set", map[string]any{
		"name":    name,
		"value":   value,
		"version": version,
	})
	if err != nil {
		return 0, err
	}
	var res docResult
	if len(bytes.TrimSpace(raw)) == 0 {
		return version + 1, nil
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, fmt.Errorf("parse doc.set result: %w", err)
	}
	return res.Version, nil
}

var (
	fleetNamePrefixRe = regexp.MustCompile(`^fl\d+-`)
	fleetOrchPrefixRe = regexp.MustCompile(`^fl\d+-orchestrator`)
	tabCounterRe      = regexp.MustCompile(`^(.*) #([1-9]\d*)$`)
	rawSpaceIDRe      = regexp.MustCompile(`^sp[a-zA-Z0-9_-]+$`)
)

// SpaceInfo describes one space entry in the herdr-app layout document.
type SpaceInfo struct {
	ID     string
	Name   string
	Folder string
}

// IsRawSpaceID reports whether ref already looks like a raw herdr space ID
// (e.g. "sp..." without whitespace or path separators).
func IsRawSpaceID(ref string) bool {
	return rawSpaceIDRe.MatchString(strings.TrimSpace(ref))
}

// ListSpacesDoc extracts all spaces from a herdr-app layout document.
func ListSpacesDoc(docBytes []byte) ([]SpaceInfo, error) {
	var doc map[string]any
	if err := json.Unmarshal(docBytes, &doc); err != nil {
		return nil, fmt.Errorf("list spaces: parse doc: %w", err)
	}
	if doc == nil {
		return nil, errors.New("list spaces: doc is null")
	}
	rawSpaces, ok := doc["spaces"]
	if !ok {
		return nil, errors.New("list spaces: missing spaces array")
	}
	spaces, ok := rawSpaces.([]any)
	if !ok {
		return nil, errors.New("list spaces: spaces is not an array")
	}
	out := make([]SpaceInfo, 0, len(spaces))
	for _, raw := range spaces {
		sp, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		id, _ := sp["id"].(string)
		name, _ := sp["name"].(string)
		folder, _ := sp["folder"].(string)
		out = append(out, SpaceInfo{
			ID:     strings.TrimSpace(id),
			Name:   strings.TrimSpace(name),
			Folder: strings.TrimSpace(folder),
		})
	}
	return out, nil
}

// ListSpaces reads the herdr-app layout doc via client.DocGet and returns all spaces.
func ListSpaces(ctx context.Context, client *Client) ([]SpaceInfo, error) {
	if client == nil {
		return nil, errors.New("list spaces: nil client")
	}
	val, _, err := client.DocGet(ctx, herdrAppDocName)
	if err != nil {
		return nil, err
	}
	return ListSpacesDoc(val)
}

// ResolveSpaceID resolves ref to a unique space ID from spaces. Exact ID
// matches win first; otherwise ref is matched against space name, or the
// folder basename when name is empty (e.g. the dotfiles space). It fails
// closed on zero matches or duplicate/ambiguous matches.
func ResolveSpaceID(spaces []SpaceInfo, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("resolve space: empty space reference")
	}
	var idMatches []string
	for _, sp := range spaces {
		if sp.ID != "" && sp.ID == ref {
			idMatches = append(idMatches, sp.ID)
		}
	}
	if len(idMatches) == 1 {
		return idMatches[0], nil
	}
	if len(idMatches) > 1 {
		return "", fmt.Errorf("resolve space: space id %q is ambiguous (%d matches)", ref, len(idMatches))
	}

	var nameMatches []string
	for _, sp := range spaces {
		if sp.ID == "" {
			continue
		}
		if sp.Name == ref || (sp.Name == "" && sp.Folder != "" && filepath.Base(sp.Folder) == ref) {
			nameMatches = append(nameMatches, sp.ID)
		}
	}
	switch len(nameMatches) {
	case 0:
		return "", fmt.Errorf("resolve space: space %q not found in herdr layout doc", ref)
	case 1:
		return nameMatches[0], nil
	default:
		return "", fmt.Errorf("resolve space: space %q is ambiguous (%d matching spaces: %s)", ref, len(nameMatches), strings.Join(nameMatches, ", "))
	}
}

// ResolveSpace returns ref directly when it is already a raw sp... ID;
// otherwise it resolves ref against the herdr-app layout doc via client.DocGet
// and fails closed on 0 or >1 matches.
func ResolveSpace(ctx context.Context, client *Client, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("resolve space: empty space reference")
	}
	if IsRawSpaceID(ref) {
		return ref, nil
	}
	spaces, err := ListSpaces(ctx, client)
	if err != nil {
		return "", err
	}
	return ResolveSpaceID(spaces, ref)
}

// DefaultTabBaseName derives a human-readable Herdr tab base name for a fleet
// session. Orchestrator lineages map to "coordinator" unless lineageID is a
// non-empty custom name (not "orchestrator" and not starting with fl<d>-orchestrator).
func DefaultTabBaseName(lineageID, shortLane, termName string) string {
	lin := strings.TrimSpace(lineageID)
	lane := strings.TrimSpace(shortLane)
	term := strings.TrimSpace(termName)

	if lin == "orchestrator" || (lane == "orchestrator" && (lin == "" || fleetOrchPrefixRe.MatchString(lin))) {
		return "coordinator"
	}
	if lin != "" {
		stripped := strings.TrimSpace(fleetNamePrefixRe.ReplaceAllString(lin, ""))
		if stripped != "" {
			return stripped
		}
		return lin
	}
	if term != "" {
		stripped := strings.TrimSpace(fleetNamePrefixRe.ReplaceAllString(term, ""))
		if stripped != "" {
			return stripped
		}
		return term
	}
	if lane != "" {
		return lane
	}
	return "session"
}

// SplitTabCounter splits a trailing " #<positive-int>" suffix from name.
func SplitTabCounter(name string) (base string, counter int, hasCounter bool) {
	trimmed := strings.TrimSpace(name)
	m := tabCounterRe.FindStringSubmatch(trimmed)
	if m == nil {
		return trimmed, 0, false
	}
	n, err := strconv.Atoi(m[2])
	if err != nil || n < 1 {
		return trimmed, 0, false
	}
	return strings.TrimSpace(m[1]), n, true
}

// FormatTabName formats a tab name as "<base> #<seq>", clamping seq < 1 to 1.
func FormatTabName(base string, seq int) string {
	if seq < 1 {
		seq = 1
	}
	return fmt.Sprintf("%s #%d", strings.TrimSpace(base), seq)
}

// NextCycleTabName computes the next tab name during a respawn cycle,
// preserving any custom user-assigned base name and incrementing its counter.
func NextCycleTabName(existingName, fallbackBase string, cycleSeq int) string {
	if strings.TrimSpace(existingName) != "" {
		base, counter, hasCounter := SplitTabCounter(existingName)
		if hasCounter {
			return FormatTabName(base, counter+1)
		}
		next := cycleSeq
		if next < 2 {
			next = 2
		}
		return FormatTabName(base, next)
	}
	next := cycleSeq
	if next < 2 {
		next = 2
	}
	return FormatTabName(fallbackBase, next)
}

func applyTabName(tab map[string]any, nameFn func(existing string) string) bool {
	if nameFn == nil {
		return false
	}
	existing, _ := tab["name"].(string)
	want := nameFn(existing)
	if want == existing {
		return false
	}
	tab["name"] = want
	return true
}

// PinOrchestratorLeft pins newAddr to the left-most tab (tabs[0]) in spaceID
// inside the herdr-app document, retrying up to 4 times on version conflict.
func PinOrchestratorLeft(ctx context.Context, client *Client, spaceID, newAddr, oldAddr string) (bool, error) {
	return PinOrchestratorLeftWithName(ctx, client, spaceID, newAddr, oldAddr, nil)
}

// PinOrchestratorLeftWithName pins newAddr to tabs[0] in spaceID and applies
// nameFn (when non-nil) to the tab's name.
func PinOrchestratorLeftWithName(ctx context.Context, client *Client, spaceID, newAddr, oldAddr string, nameFn func(existing string) string) (bool, error) {
	return updateDocWithRetry(ctx, client, func(val []byte) ([]byte, bool, error) {
		return pinTabLeftWithName(val, spaceID, newAddr, oldAddr, nameFn)
	})
}

// ReplaceTabInPlace replaces oldAddr with newAddr inside oldAddr's exact
// original tab index in spaceID, removing any duplicate adopt:tb:<newAddr> tab.
func ReplaceTabInPlace(ctx context.Context, client *Client, spaceID, newAddr, oldAddr string) (bool, error) {
	return ReplaceTabInPlaceWithName(ctx, client, spaceID, newAddr, oldAddr, nil)
}

// ReplaceTabInPlaceWithName replaces oldAddr with newAddr in place in spaceID
// and applies nameFn (when non-nil) to the tab's name.
func ReplaceTabInPlaceWithName(ctx context.Context, client *Client, spaceID, newAddr, oldAddr string, nameFn func(existing string) string) (bool, error) {
	return updateDocWithRetry(ctx, client, func(val []byte) ([]byte, bool, error) {
		return replaceTabWithName(val, spaceID, newAddr, oldAddr, nameFn)
	})
}

// SetTabName updates addr's tab name in place (without reordering) in spaceID,
// retrying up to 4 times on version conflict.
func SetTabName(ctx context.Context, client *Client, spaceID, addr string, nameFn func(existing string) string) (bool, error) {
	return updateDocWithRetry(ctx, client, func(val []byte) ([]byte, bool, error) {
		return SetTabNameDoc(val, spaceID, addr, nameFn)
	})
}

// SetTabNameDoc updates the name of the tab containing addr in place without
// reordering, or appends newAdoptTab(addr) with the computed name if absent.
func SetTabNameDoc(docBytes []byte, spaceID, addr string, nameFn func(existing string) string) (updated []byte, changed bool, err error) {
	addr = strings.TrimSpace(addr)
	spaceID = strings.TrimSpace(spaceID)
	if addr == "" {
		return nil, false, errors.New("set tab name: empty addr")
	}

	var doc map[string]any
	if err := json.Unmarshal(docBytes, &doc); err != nil {
		return nil, false, fmt.Errorf("set tab name: parse doc: %w", err)
	}
	if doc == nil {
		return nil, false, errors.New("set tab name: doc is null")
	}

	rawSpaces, ok := doc["spaces"]
	if !ok {
		return nil, false, errors.New("set tab name: missing spaces array")
	}
	spaces, ok := rawSpaces.([]any)
	if !ok {
		return nil, false, errors.New("set tab name: spaces is not an array")
	}

	spaceIdx := findTargetSpace(spaces, spaceID, addr, "")
	if spaceIdx < 0 {
		if spaceID != "" {
			return nil, false, fmt.Errorf("set tab name: space %q not found", spaceID)
		}
		return nil, false, fmt.Errorf("set tab name: no space contains %q", addr)
	}

	space, ok := spaces[spaceIdx].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("set tab name: space %d is not an object", spaceIdx)
	}

	var tabs []any
	if rawTabs, exists := space["tabs"]; exists && rawTabs != nil {
		tabs, ok = rawTabs.([]any)
		if !ok {
			return nil, false, fmt.Errorf("set tab name: space %d tabs is not an array", spaceIdx)
		}
	}

	for i, rawTab := range tabs {
		tab, ok := rawTab.(map[string]any)
		if !ok {
			continue
		}
		if tabContainsTerminal(tab, addr) {
			if !applyTabName(tab, nameFn) {
				return docBytes, false, nil
			}
			tabs[i] = tab
			space["tabs"] = tabs
			spaces[spaceIdx] = space
			doc["spaces"] = spaces
			out, err := json.Marshal(doc)
			if err != nil {
				return nil, false, fmt.Errorf("set tab name: marshal doc: %w", err)
			}
			return out, true, nil
		}
	}

	newTab := newAdoptTab(addr)
	applyTabName(newTab, nameFn)
	tabs = append(tabs, newTab)
	space["tabs"] = tabs
	spaces[spaceIdx] = space
	doc["spaces"] = spaces
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false, fmt.Errorf("set tab name: marshal doc: %w", err)
	}
	return out, true, nil
}

func generateSpaceID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("create space: generate id: %w", err)
	}
	return "sp" + hex.EncodeToString(b[:]), nil
}

// CreateSpaceDoc appends a new space with the given name and spaceID (or a
// generated sp<32-hex> ID when spaceID is empty) to doc["spaces"], preserving
// all existing spaces and unknown top-level fields.
func CreateSpaceDoc(docBytes []byte, spaceID, name string) (updated []byte, createdID string, err error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, "", errors.New("create space: empty name")
	}
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		spaceID, err = generateSpaceID()
		if err != nil {
			return nil, "", err
		}
	}

	var doc map[string]any
	if err := json.Unmarshal(docBytes, &doc); err != nil {
		return nil, "", fmt.Errorf("create space: parse doc: %w", err)
	}
	if doc == nil {
		return nil, "", errors.New("create space: doc is null")
	}

	rawSpaces, ok := doc["spaces"]
	if !ok {
		return nil, "", errors.New("create space: missing spaces array")
	}
	spaces, ok := rawSpaces.([]any)
	if !ok {
		return nil, "", errors.New("create space: spaces is not an array")
	}

	for _, raw := range spaces {
		sp, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if id, _ := sp["id"].(string); id == spaceID {
			return nil, "", fmt.Errorf("create space: space %q already exists", spaceID)
		}
	}

	newSpace := map[string]any{
		"folder": "",
		"id":     spaceID,
		"name":   name,
		"tabs":   []any{},
	}
	spaces = append(spaces, newSpace)
	doc["spaces"] = spaces

	out, err := json.Marshal(doc)
	if err != nil {
		return nil, "", fmt.Errorf("create space: marshal doc: %w", err)
	}
	return out, spaceID, nil
}

// CreateSpace appends a new space to the herdr-app document via
// updateDocWithRetry and returns the created space ID.
func CreateSpace(ctx context.Context, client *Client, spaceID, name string) (string, error) {
	spaceID = strings.TrimSpace(spaceID)
	if spaceID == "" {
		id, err := generateSpaceID()
		if err != nil {
			return "", err
		}
		spaceID = id
	}
	var createdID string
	_, err := updateDocWithRetry(ctx, client, func(val []byte) ([]byte, bool, error) {
		updated, id, err := CreateSpaceDoc(val, spaceID, name)
		if err != nil {
			return nil, false, err
		}
		createdID = id
		return updated, true, nil
	})
	if err != nil {
		return "", err
	}
	return createdID, nil
}

func updateDocWithRetry(ctx context.Context, client *Client, transform func([]byte) ([]byte, bool, error)) (bool, error) {
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		val, ver, err := client.DocGet(ctx, herdrAppDocName)
		if err != nil {
			return false, err
		}
		updated, changed, err := transform(val)
		if err != nil {
			return false, err
		}
		if !changed {
			return false, nil
		}
		_, err = client.DocSet(ctx, herdrAppDocName, updated, ver)
		if err == nil {
			return true, nil
		}
		if isVersionConflict(err) && attempt+1 < maxAttempts {
			continue
		}
		return false, err
	}
	return false, errors.New("doc update: exhausted retries")
}

func isVersionConflict(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "conflict") ||
		strings.Contains(msg, "mismatch") ||
		strings.Contains(msg, "stale") ||
		strings.Contains(msg, "precondition") ||
		(strings.Contains(msg, "version") && strings.Contains(msg, "expected")) ||
		(strings.Contains(msg, "is at version") && strings.Contains(msg, ", not "))
}

// PinTabLeft moves, swaps in-place, or prepends a tab holding newAddr to tabs[0]
// of the target space in a herdr-app JSON document while preserving all unknown fields.
func PinTabLeft(docBytes []byte, spaceID, newAddr, oldAddr string) (updated []byte, changed bool, err error) {
	return pinTabLeftWithName(docBytes, spaceID, newAddr, oldAddr, nil)
}

func pinTabLeftWithName(docBytes []byte, spaceID, newAddr, oldAddr string, nameFn func(existing string) string) (updated []byte, changed bool, err error) {
	newAddr = strings.TrimSpace(newAddr)
	oldAddr = strings.TrimSpace(oldAddr)
	spaceID = strings.TrimSpace(spaceID)
	if newAddr == "" {
		return nil, false, errors.New("pin tab left: empty newAddr")
	}

	var doc map[string]any
	if err := json.Unmarshal(docBytes, &doc); err != nil {
		return nil, false, fmt.Errorf("pin tab left: parse doc: %w", err)
	}
	if doc == nil {
		return nil, false, errors.New("pin tab left: doc is null")
	}

	rawSpaces, ok := doc["spaces"]
	if !ok {
		return nil, false, errors.New("pin tab left: missing spaces array")
	}
	spaces, ok := rawSpaces.([]any)
	if !ok {
		return nil, false, errors.New("pin tab left: spaces is not an array")
	}

	spaceIdx := findTargetSpace(spaces, spaceID, newAddr, oldAddr)
	if spaceIdx < 0 {
		if spaceID != "" {
			return nil, false, fmt.Errorf("pin tab left: space %q not found", spaceID)
		}
		return nil, false, fmt.Errorf("pin tab left: no space contains %q or %q", newAddr, oldAddr)
	}

	space, ok := spaces[spaceIdx].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("pin tab left: space %d is not an object", spaceIdx)
	}

	var tabs []any
	if rawTabs, exists := space["tabs"]; exists && rawTabs != nil {
		tabs, ok = rawTabs.([]any)
		if !ok {
			return nil, false, fmt.Errorf("pin tab left: space %d tabs is not an array", spaceIdx)
		}
	}

	oldIdx := -1
	if oldAddr != "" {
		for i, rawTab := range tabs {
			tab, ok := rawTab.(map[string]any)
			if !ok {
				continue
			}
			if tabContainsTerminal(tab, oldAddr) {
				oldIdx = i
				break
			}
		}
	}

	newIdx := -1
	for i, rawTab := range tabs {
		tab, ok := rawTab.(map[string]any)
		if !ok {
			continue
		}
		if tabContainsTerminal(tab, newAddr) {
			newIdx = i
			break
		}
	}

	var nextTabs []any
	if oldIdx >= 0 {
		targetTab := tabs[oldIdx].(map[string]any)
		swapped := false
		if root, ok := targetTab["root"].(map[string]any); ok && oldAddr != newAddr {
			swapped = replaceTerminal(root, oldAddr, newAddr)
		}
		renamed := applyTabName(targetTab, nameFn)
		dupRemoved := false
		nextTabs = make([]any, 0, len(tabs))
		nextTabs = append(nextTabs, targetTab)
		for i, rawTab := range tabs {
			if i == oldIdx {
				continue
			}
			if tab, ok := rawTab.(map[string]any); ok && tabSoleTerminal(tab, newAddr) {
				dupRemoved = true
				continue
			}
			nextTabs = append(nextTabs, rawTab)
		}
		if !swapped && !renamed && oldIdx == 0 && !dupRemoved {
			return docBytes, false, nil
		}
	} else if newIdx >= 0 {
		targetTab := tabs[newIdx].(map[string]any)
		renamed := applyTabName(targetTab, nameFn)
		dupRemoved := false
		nextTabs = make([]any, 0, len(tabs))
		nextTabs = append(nextTabs, targetTab)
		for i, rawTab := range tabs {
			if i == newIdx {
				continue
			}
			if tab, ok := rawTab.(map[string]any); ok && tabSoleTerminal(tab, newAddr) {
				dupRemoved = true
				continue
			}
			nextTabs = append(nextTabs, rawTab)
		}
		if !renamed && newIdx == 0 && !dupRemoved {
			return docBytes, false, nil
		}
	} else {
		newTab := newAdoptTab(newAddr)
		applyTabName(newTab, nameFn)
		nextTabs = make([]any, 0, len(tabs)+1)
		nextTabs = append(nextTabs, newTab)
		nextTabs = append(nextTabs, tabs...)
	}

	space["tabs"] = nextTabs
	spaces[spaceIdx] = space
	doc["spaces"] = spaces

	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false, fmt.Errorf("pin tab left: marshal doc: %w", err)
	}
	return out, true, nil
}

// ReplaceTab swaps oldAddr -> newAddr inside oldAddr's exact original tab index
// and tab ID in the target space, removes any duplicate tab whose sole terminal
// is newAddr, and leaves the tab at its original position (does NOT move to tabs[0]).
func ReplaceTab(docBytes []byte, spaceID, newAddr, oldAddr string) (updated []byte, changed bool, err error) {
	return replaceTabWithName(docBytes, spaceID, newAddr, oldAddr, nil)
}

func replaceTabWithName(docBytes []byte, spaceID, newAddr, oldAddr string, nameFn func(existing string) string) (updated []byte, changed bool, err error) {
	newAddr = strings.TrimSpace(newAddr)
	oldAddr = strings.TrimSpace(oldAddr)
	spaceID = strings.TrimSpace(spaceID)
	if newAddr == "" {
		return nil, false, errors.New("replace tab: empty newAddr")
	}

	var doc map[string]any
	if err := json.Unmarshal(docBytes, &doc); err != nil {
		return nil, false, fmt.Errorf("replace tab: parse doc: %w", err)
	}
	if doc == nil {
		return nil, false, errors.New("replace tab: doc is null")
	}

	rawSpaces, ok := doc["spaces"]
	if !ok {
		return nil, false, errors.New("replace tab: missing spaces array")
	}
	spaces, ok := rawSpaces.([]any)
	if !ok {
		return nil, false, errors.New("replace tab: spaces is not an array")
	}

	spaceIdx := findTargetSpace(spaces, spaceID, newAddr, oldAddr)
	if spaceIdx < 0 {
		if spaceID != "" {
			return nil, false, fmt.Errorf("replace tab: space %q not found", spaceID)
		}
		return nil, false, fmt.Errorf("replace tab: no space contains %q or %q", newAddr, oldAddr)
	}

	space, ok := spaces[spaceIdx].(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("replace tab: space %d is not an object", spaceIdx)
	}

	var tabs []any
	if rawTabs, exists := space["tabs"]; exists && rawTabs != nil {
		tabs, ok = rawTabs.([]any)
		if !ok {
			return nil, false, fmt.Errorf("replace tab: space %d tabs is not an array", spaceIdx)
		}
	}

	oldIdx := -1
	if oldAddr != "" {
		for i, rawTab := range tabs {
			tab, ok := rawTab.(map[string]any)
			if !ok {
				continue
			}
			if tabContainsTerminal(tab, oldAddr) {
				oldIdx = i
				break
			}
		}
	}

	newIdx := -1
	for i, rawTab := range tabs {
		tab, ok := rawTab.(map[string]any)
		if !ok {
			continue
		}
		if tabContainsTerminal(tab, newAddr) {
			newIdx = i
			break
		}
	}

	var nextTabs []any
	if oldIdx >= 0 {
		targetTab := tabs[oldIdx].(map[string]any)
		swapped := false
		if root, ok := targetTab["root"].(map[string]any); ok && oldAddr != newAddr {
			swapped = replaceTerminal(root, oldAddr, newAddr)
		}
		renamed := applyTabName(targetTab, nameFn)
		dupRemoved := false
		nextTabs = make([]any, 0, len(tabs))
		for i, rawTab := range tabs {
			if i == oldIdx {
				nextTabs = append(nextTabs, targetTab)
				continue
			}
			if tab, ok := rawTab.(map[string]any); ok && tabSoleTerminal(tab, newAddr) {
				dupRemoved = true
				continue
			}
			nextTabs = append(nextTabs, rawTab)
		}
		if !swapped && !renamed && !dupRemoved {
			return docBytes, false, nil
		}
	} else if newIdx >= 0 {
		targetTab := tabs[newIdx].(map[string]any)
		renamed := applyTabName(targetTab, nameFn)
		dupRemoved := false
		nextTabs = make([]any, 0, len(tabs))
		for i, rawTab := range tabs {
			if i == newIdx {
				nextTabs = append(nextTabs, targetTab)
				continue
			}
			if tab, ok := rawTab.(map[string]any); ok && tabSoleTerminal(tab, newAddr) {
				dupRemoved = true
				continue
			}
			nextTabs = append(nextTabs, rawTab)
		}
		if !renamed && !dupRemoved {
			return docBytes, false, nil
		}
	} else {
		newTab := newAdoptTab(newAddr)
		applyTabName(newTab, nameFn)
		nextTabs = make([]any, 0, len(tabs)+1)
		nextTabs = append(nextTabs, tabs...)
		nextTabs = append(nextTabs, newTab)
	}

	space["tabs"] = nextTabs
	spaces[spaceIdx] = space
	doc["spaces"] = spaces

	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false, fmt.Errorf("replace tab: marshal doc: %w", err)
	}
	return out, true, nil
}

func findTargetSpace(spaces []any, spaceID, newAddr, oldAddr string) int {
	if spaceID != "" {
		for i, raw := range spaces {
			sp, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if id, _ := sp["id"].(string); id == spaceID {
				return i
			}
		}
		return -1
	}
	for i, raw := range spaces {
		sp, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		tabs, _ := sp["tabs"].([]any)
		for _, rawTab := range tabs {
			tab, ok := rawTab.(map[string]any)
			if !ok {
				continue
			}
			if (oldAddr != "" && tabContainsTerminal(tab, oldAddr)) || tabContainsTerminal(tab, newAddr) {
				return i
			}
		}
	}
	return -1
}

func newAdoptTab(addr string) map[string]any {
	return map[string]any{
		"id":   "adopt:tb:" + addr,
		"name": "",
		"root": map[string]any{
			"children": []any{
				map[string]any{
					"content": map[string]any{
						"terminal": addr,
					},
					"id":   "adopt:p:" + addr,
					"type": "block",
				},
			},
			"id":   "adopt:tb:" + addr,
			"type": "row",
		},
	}
}

func tabContainsTerminal(tab map[string]any, addr string) bool {
	root, ok := tab["root"].(map[string]any)
	if !ok {
		return false
	}
	return nodeContainsTerminal(root, addr)
}

func nodeContainsTerminal(node map[string]any, addr string) bool {
	if content, ok := node["content"].(map[string]any); ok {
		if t, _ := content["terminal"].(string); t == addr {
			return true
		}
	}
	if children, ok := node["children"].([]any); ok {
		for _, child := range children {
			if cm, ok := child.(map[string]any); ok && nodeContainsTerminal(cm, addr) {
				return true
			}
		}
	}
	return false
}

func tabSoleTerminal(tab map[string]any, addr string) bool {
	root, ok := tab["root"].(map[string]any)
	if !ok {
		return false
	}
	var terminals []string
	collectTerminals(root, &terminals)
	if len(terminals) == 0 {
		return false
	}
	for _, t := range terminals {
		if t != addr {
			return false
		}
	}
	return true
}

func collectTerminals(node map[string]any, out *[]string) {
	if content, ok := node["content"].(map[string]any); ok {
		if t, ok := content["terminal"].(string); ok && t != "" {
			*out = append(*out, t)
		}
	}
	if children, ok := node["children"].([]any); ok {
		for _, child := range children {
			if cm, ok := child.(map[string]any); ok {
				collectTerminals(cm, out)
			}
		}
	}
}

func replaceTerminal(node map[string]any, oldAddr, newAddr string) bool {
	changed := false
	if content, ok := node["content"].(map[string]any); ok {
		if t, _ := content["terminal"].(string); t == oldAddr {
			content["terminal"] = newAddr
			node["content"] = content
			changed = true
		}
	}
	if children, ok := node["children"].([]any); ok {
		for i, child := range children {
			if cm, ok := child.(map[string]any); ok {
				if replaceTerminal(cm, oldAddr, newAddr) {
					children[i] = cm
					changed = true
				}
			}
		}
		node["children"] = children
	}
	return changed
}

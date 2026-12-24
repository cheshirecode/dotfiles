package hc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

// PinOrchestratorLeft pins newAddr to the left-most tab (tabs[0]) in spaceID
// inside the herdr-app document, retrying up to 3 times on version conflict.
func PinOrchestratorLeft(ctx context.Context, client *Client, spaceID, newAddr, oldAddr string) (bool, error) {
	return updateDocWithRetry(ctx, client, func(val []byte) ([]byte, bool, error) {
		return PinTabLeft(val, spaceID, newAddr, oldAddr)
	})
}

// ReplaceTabInPlace replaces oldAddr with newAddr inside oldAddr's exact
// original tab index in spaceID, removing any duplicate adopt:tb:<newAddr> tab.
func ReplaceTabInPlace(ctx context.Context, client *Client, spaceID, newAddr, oldAddr string) (bool, error) {
	return updateDocWithRetry(ctx, client, func(val []byte) ([]byte, bool, error) {
		return ReplaceTab(val, spaceID, newAddr, oldAddr)
	})
}

func updateDocWithRetry(ctx context.Context, client *Client, transform func([]byte) ([]byte, bool, error)) (bool, error) {
	const maxAttempts = 3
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
		(strings.Contains(msg, "version") && strings.Contains(msg, "expected"))
}

// PinTabLeft moves, swaps in-place, or prepends a tab holding newAddr to tabs[0]
// of the target space in a herdr-app JSON document while preserving all unknown fields.
func PinTabLeft(docBytes []byte, spaceID, newAddr, oldAddr string) (updated []byte, changed bool, err error) {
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
		if !swapped && oldIdx == 0 && !dupRemoved {
			return docBytes, false, nil
		}
	} else if newIdx >= 0 {
		dupRemoved := false
		nextTabs = make([]any, 0, len(tabs))
		nextTabs = append(nextTabs, tabs[newIdx])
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
		if newIdx == 0 && !dupRemoved {
			return docBytes, false, nil
		}
	} else {
		nextTabs = make([]any, 0, len(tabs)+1)
		nextTabs = append(nextTabs, newAdoptTab(newAddr))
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
		if !swapped && !dupRemoved {
			return docBytes, false, nil
		}
	} else if newIdx >= 0 {
		dupRemoved := false
		nextTabs = make([]any, 0, len(tabs))
		for i, rawTab := range tabs {
			if i == newIdx {
				nextTabs = append(nextTabs, rawTab)
				continue
			}
			if tab, ok := rawTab.(map[string]any); ok && tabSoleTerminal(tab, newAddr) {
				dupRemoved = true
				continue
			}
			nextTabs = append(nextTabs, rawTab)
		}
		if !dupRemoved {
			return docBytes, false, nil
		}
	} else {
		nextTabs = make([]any, 0, len(tabs)+1)
		nextTabs = append(nextTabs, tabs...)
		nextTabs = append(nextTabs, newAdoptTab(newAddr))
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

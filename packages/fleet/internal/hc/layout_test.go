package hc

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

type fakeStdinRunner struct {
	calls []fakeStdinCall
	reply func(stdin []byte, args []string) ([]byte, []byte, int, error)
}

type fakeStdinCall struct {
	dir   string
	stdin []byte
	args  []string
}

func (f *fakeStdinRunner) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	return f.RunWithInput(ctx, dir, nil, args...)
}

func (f *fakeStdinRunner) RunWithInput(_ context.Context, dir string, stdin []byte, args ...string) ([]byte, []byte, int, error) {
	copiedArgs := append([]string{}, args...)
	copiedStdin := append([]byte{}, stdin...)
	f.calls = append(f.calls, fakeStdinCall{dir: dir, stdin: copiedStdin, args: copiedArgs})
	return f.reply(copiedStdin, copiedArgs)
}

func TestPinTabLeft(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		doc         string
		spaceID     string
		newAddr     string
		oldAddr     string
		wantChanged bool
		wantErr     bool
		check       func(t *testing.T, updated []byte)
	}{
		{
			name: "in-place swap keeps tab id removes adopt duplicate preserves unknown fields",
			doc: `{
				"version_note": "keep-me",
				"spaces": [
					{
						"id": "sp1",
						"extra_space": true,
						"tabs": [
							{
								"id": "tab-other",
								"name": "notes",
								"root": {"id": "r0", "type": "row", "children": [{"id": "p0", "type": "block", "content": {"terminal": "t20"}}]}
							},
							{
								"id": "tab-orch",
								"name": "orchestrator",
								"extra_tab": "preserved",
								"root": {"id": "r-orch", "type": "row", "extra_root": 7, "children": [{"id": "p-orch", "type": "block", "extra_pane": "yes", "content": {"terminal": "t16", "extra_content": 1}}]}
							},
							{
								"id": "adopt:tb:t1q",
								"name": "",
								"root": {"id": "adopt:tb:t1q", "type": "row", "children": [{"id": "adopt:p:t1q", "type": "block", "content": {"terminal": "t1q"}}]}
							}
						]
					}
				]
			}`,
			spaceID:     "sp1",
			newAddr:     "t1q",
			oldAddr:     "t16",
			wantChanged: true,
			check: func(t *testing.T, updated []byte) {
				var doc map[string]any
				if err := json.Unmarshal(updated, &doc); err != nil {
					t.Fatalf("unmarshal updated: %v", err)
				}
				if doc["version_note"] != "keep-me" {
					t.Errorf("lost top-level unknown field: %v", doc["version_note"])
				}
				sp := doc["spaces"].([]any)[0].(map[string]any)
				if sp["extra_space"] != true {
					t.Errorf("lost space unknown field: %v", sp["extra_space"])
				}
				tabs := sp["tabs"].([]any)
				if len(tabs) != 2 {
					t.Fatalf("got %d tabs, want 2 (duplicate adopt:tb:t1q removed)", len(tabs))
				}
				first := tabs[0].(map[string]any)
				if first["id"] != "tab-orch" {
					t.Errorf("tabs[0].id = %v, want tab-orch", first["id"])
				}
				if first["extra_tab"] != "preserved" {
					t.Errorf("lost tab unknown field: %v", first["extra_tab"])
				}
				root := first["root"].(map[string]any)
				if root["extra_root"] != float64(7) {
					t.Errorf("lost root unknown field: %v", root["extra_root"])
				}
				pane := root["children"].([]any)[0].(map[string]any)
				if pane["id"] != "p-orch" {
					t.Errorf("pane.id = %v, want p-orch", pane["id"])
				}
				if pane["extra_pane"] != "yes" {
					t.Errorf("lost pane unknown field: %v", pane["extra_pane"])
				}
				content := pane["content"].(map[string]any)
				if content["terminal"] != "t1q" {
					t.Errorf("content.terminal = %v, want t1q", content["terminal"])
				}
				if content["extra_content"] != float64(1) {
					t.Errorf("lost content unknown field: %v", content["extra_content"])
				}
			},
		},
		{
			name: "move existing tab to left when oldAddr empty",
			doc: `{
				"spaces": [{
					"id": "sp1",
					"tabs": [
						{"id": "tab-a", "name": "a", "root": {"id": "ra", "type": "row", "children": [{"id": "pa", "type": "block", "content": {"terminal": "t1"}}]}},
						{"id": "tab-b", "name": "b", "root": {"id": "rb", "type": "row", "children": [{"id": "pb", "type": "block", "content": {"terminal": "t2"}}]}}
					]
				}]
			}`,
			spaceID:     "sp1",
			newAddr:     "t2",
			oldAddr:     "",
			wantChanged: true,
			check: func(t *testing.T, updated []byte) {
				var doc map[string]any
				_ = json.Unmarshal(updated, &doc)
				tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
				if tabs[0].(map[string]any)["id"] != "tab-b" || tabs[1].(map[string]any)["id"] != "tab-a" {
					t.Fatalf("unexpected tab order: %v", tabs)
				}
			},
		},
		{
			name: "prepend adopt tab when neither oldAddr nor newAddr present",
			doc: `{
				"spaces": [{
					"id": "sp1",
					"tabs": [
						{"id": "tab-a", "name": "a", "root": {"id": "ra", "type": "row", "children": [{"id": "pa", "type": "block", "content": {"terminal": "t1"}}]}}
					]
				}]
			}`,
			spaceID:     "sp1",
			newAddr:     "t9",
			oldAddr:     "",
			wantChanged: true,
			check: func(t *testing.T, updated []byte) {
				var doc map[string]any
				_ = json.Unmarshal(updated, &doc)
				tabs := doc["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
				if len(tabs) != 2 {
					t.Fatalf("got %d tabs, want 2", len(tabs))
				}
				wantTab := map[string]any{
					"id":   "adopt:tb:t9",
					"name": "",
					"root": map[string]any{
						"children": []any{
							map[string]any{
								"content": map[string]any{"terminal": "t9"},
								"id":      "adopt:p:t9",
								"type":    "block",
							},
						},
						"id":   "adopt:tb:t9",
						"type": "row",
					},
				}
				if !reflect.DeepEqual(tabs[0], wantTab) {
					t.Fatalf("tabs[0] = %#v\nwant %#v", tabs[0], wantTab)
				}
			},
		},
		{
			name: "idempotent no-op when tabs[0] already holds newAddr with no duplicates",
			doc: `{
				"spaces": [{
					"id": "sp1",
					"tabs": [
						{"id": "tab-orch", "name": "", "root": {"id": "ro", "type": "row", "children": [{"id": "po", "type": "block", "content": {"terminal": "t1q"}}]}},
						{"id": "tab-work", "name": "", "root": {"id": "rw", "type": "row", "children": [{"id": "pw", "type": "block", "content": {"terminal": "t2"}}]}}
					]
				}]
			}`,
			spaceID:     "sp1",
			newAddr:     "t1q",
			oldAddr:     "",
			wantChanged: false,
		},
		{
			name: "multi-space isolation leaves other spaces untouched",
			doc: `{
				"spaces": [
					{
						"id": "sp1",
						"tabs": [
							{"id": "sp1-a", "name": "", "root": {"id": "r1", "type": "row", "children": [{"id": "p1", "type": "block", "content": {"terminal": "t1"}}]}},
							{"id": "sp1-b", "name": "", "root": {"id": "r2", "type": "row", "children": [{"id": "p2", "type": "block", "content": {"terminal": "t2"}}]}}
						]
					},
					{
						"id": "sp2",
						"tabs": [
							{"id": "sp2-a", "name": "", "root": {"id": "r3", "type": "row", "children": [{"id": "p3", "type": "block", "content": {"terminal": "t3"}}]}},
							{"id": "sp2-b", "name": "", "root": {"id": "r4", "type": "row", "children": [{"id": "p4", "type": "block", "content": {"terminal": "t4"}}]}}
						]
					}
				]
			}`,
			spaceID:     "",
			newAddr:     "t4",
			oldAddr:     "",
			wantChanged: true,
			check: func(t *testing.T, updated []byte) {
				var doc map[string]any
				_ = json.Unmarshal(updated, &doc)
				spaces := doc["spaces"].([]any)
				sp1Tabs := spaces[0].(map[string]any)["tabs"].([]any)
				if sp1Tabs[0].(map[string]any)["id"] != "sp1-a" || sp1Tabs[1].(map[string]any)["id"] != "sp1-b" {
					t.Errorf("sp1 unexpectedly modified: %v", sp1Tabs)
				}
				sp2Tabs := spaces[1].(map[string]any)["tabs"].([]any)
				if sp2Tabs[0].(map[string]any)["id"] != "sp2-b" || sp2Tabs[1].(map[string]any)["id"] != "sp2-a" {
					t.Errorf("sp2 tabs not pinned: %v", sp2Tabs)
				}
			},
		},
		{
			name:    "error when space not found",
			doc:     `{"spaces":[{"id":"sp1","tabs":[]}]}`,
			spaceID: "missing",
			newAddr: "t1",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, changed, err := PinTabLeft([]byte(tc.doc), tc.spaceID, tc.newAddr, tc.oldAddr)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("PinTabLeft() unexpected error: %v", err)
			}
			if changed != tc.wantChanged {
				t.Fatalf("changed = %v, want %v", changed, tc.wantChanged)
			}
			if tc.check != nil {
				tc.check(t, got)
			}
		})
	}
}

func TestPinOrchestratorLeft_RetriesOnVersionConflict(t *testing.T) {
	t.Parallel()
	step := 0
	fr := &fakeStdinRunner{
		reply: func(stdin []byte, args []string) ([]byte, []byte, int, error) {
			if !reflect.DeepEqual(args, []string{"connect"}) {
				t.Fatalf("unexpected args: %v", args)
			}
			var req rpcRequest
			if err := json.Unmarshal(stdin, &req); err != nil {
				t.Fatalf("unmarshal req: %v", err)
			}
			step++
			switch req.Method {
			case "doc.get":
				ver := 25
				if step > 2 {
					ver = 26
				}
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"version": ver,
						"value": map[string]any{
							"spaces": []any{
								map[string]any{
									"id": "sp1",
									"tabs": []any{
										map[string]any{
											"id":   "tab-1",
											"name": "",
											"root": map[string]any{"id": "r1", "type": "row", "children": []any{map[string]any{"id": "p1", "type": "block", "content": map[string]any{"terminal": "t16"}}}},
										},
									},
								},
							},
						},
					},
				}
				b, _ := json.Marshal(resp)
				return append(b, '\n'), nil, 0, nil
			case "doc.set":
				if step == 2 {
					resp := map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error": map[string]any{
							"code":    -32009,
							"message": "version conflict: expected 26",
						},
					}
					b, _ := json.Marshal(resp)
					return append(b, '\n'), nil, 0, nil
				}
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"version": 27,
					},
				}
				b, _ := json.Marshal(resp)
				return append(b, '\n'), nil, 0, nil
			default:
				t.Fatalf("unexpected method: %s", req.Method)
				return nil, nil, 1, nil
			}
		},
	}

	changed, err := PinOrchestratorLeft(context.Background(), New(fr), "sp1", "t1q", "t16")
	if err != nil {
		t.Fatalf("PinOrchestratorLeft() unexpected error: %v", err)
	}
	if !changed {
		t.Fatalf("changed = false, want true")
	}
	if len(fr.calls) != 4 {
		t.Fatalf("got %d RPC calls, want 4 (get, set conflict, get, set ok)", len(fr.calls))
	}
}

func TestReplaceTab_PreservesIndexAndRemovesDuplicate(t *testing.T) {
	t.Parallel()
	doc := `{
		"extra_top": "keep",
		"spaces": [{
			"id": "sp1",
			"tabs": [
				{"id": "tab-orch", "name": "orch", "root": {"id": "r0", "type": "row", "children": [{"id": "p0", "type": "block", "content": {"terminal": "t0"}}]}},
				{"id": "tab-1", "name": "w1", "root": {"id": "r1", "type": "row", "children": [{"id": "p1", "type": "block", "content": {"terminal": "t1"}}]}},
				{"id": "tab-worker", "name": "worker", "extra_tab": 42, "root": {"id": "rw", "type": "row", "children": [{"id": "pw", "type": "block", "content": {"terminal": "t4"}}]}},
				{"id": "tab-3", "name": "w3", "root": {"id": "r3", "type": "row", "children": [{"id": "p3", "type": "block", "content": {"terminal": "t3"}}]}},
				{"id": "adopt:tb:t12", "name": "", "root": {"id": "adopt:tb:t12", "type": "row", "children": [{"id": "adopt:p:t12", "type": "block", "content": {"terminal": "t12"}}]}}
			]
		}]
	}`

	got, changed, err := ReplaceTab([]byte(doc), "sp1", "t12", "t4")
	if err != nil {
		t.Fatalf("ReplaceTab() unexpected error: %v", err)
	}
	if !changed {
		t.Fatalf("changed = false, want true")
	}

	var parsed map[string]any
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["extra_top"] != "keep" {
		t.Errorf("lost top-level unknown field: %v", parsed["extra_top"])
	}
	tabs := parsed["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
	if len(tabs) != 4 {
		t.Fatalf("got %d tabs, want 4 (duplicate adopt:tb:t12 removed)", len(tabs))
	}
	if tabs[0].(map[string]any)["id"] != "tab-orch" {
		t.Errorf("tabs[0].id = %v, want tab-orch (must not move worker to tabs[0])", tabs[0].(map[string]any)["id"])
	}
	if tabs[1].(map[string]any)["id"] != "tab-1" {
		t.Errorf("tabs[1].id = %v, want tab-1", tabs[1].(map[string]any)["id"])
	}
	worker := tabs[2].(map[string]any)
	if worker["id"] != "tab-worker" {
		t.Fatalf("tabs[2].id = %v, want tab-worker", worker["id"])
	}
	if worker["extra_tab"] != float64(42) {
		t.Errorf("lost worker tab unknown field: %v", worker["extra_tab"])
	}
	pane := worker["root"].(map[string]any)["children"].([]any)[0].(map[string]any)
	if pane["id"] != "pw" {
		t.Errorf("pane.id = %v, want pw", pane["id"])
	}
	term := pane["content"].(map[string]any)["terminal"]
	if term != "t12" {
		t.Errorf("tabs[2] terminal = %v, want t12", term)
	}
	if tabs[3].(map[string]any)["id"] != "tab-3" {
		t.Errorf("tabs[3].id = %v, want tab-3", tabs[3].(map[string]any)["id"])
	}

	// Second call is an idempotent no-op.
	_, changed2, err := ReplaceTab(got, "sp1", "t12", "")
	if err != nil {
		t.Fatalf("second ReplaceTab() error: %v", err)
	}
	if changed2 {
		t.Fatalf("expected second ReplaceTab() to be no-op")
	}
}

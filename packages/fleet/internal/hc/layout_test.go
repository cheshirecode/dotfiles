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

func TestDefaultTabBaseName(t *testing.T) {
	t.Parallel()
	cases := []struct {
		lineage, lane, term, want string
	}{
		{"orchestrator", "orchestrator", "fl0-orchestrator-1", "coordinator"},
		{"fl0-orchestrator-1", "orchestrator", "fl0-orchestrator-1", "coordinator"},
		{"", "orchestrator", "fl0-orchestrator-2", "coordinator"},
		{"my-lead", "orchestrator", "fl0-orchestrator-1", "my-lead"},
		{"fl0-coder-1", "coder", "fl0-coder-1", "coder-1"},
		{"fl1-reviewer-1", "reviewer", "fl1-reviewer-1", "reviewer-1"},
		{"", "coder", "fl2-coder-3", "coder-3"},
		{"", "mechanic", "", "mechanic"},
		{"", "", "", "session"},
	}
	for _, tc := range cases {
		if got := DefaultTabBaseName(tc.lineage, tc.lane, tc.term); got != tc.want {
			t.Errorf("DefaultTabBaseName(%q, %q, %q) = %q, want %q", tc.lineage, tc.lane, tc.term, got, tc.want)
		}
	}
}

func TestSplitTabCounter(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in      string
		wantB   string
		wantN   int
		wantHas bool
	}{
		{"coder", "coder", 0, false},
		{"coder #1", "coder", 1, true},
		{"my tab #12", "my tab", 12, true},
		{"  coordinator #3  ", "coordinator", 3, true},
		{"coder #0", "coder #0", 0, false},
		{"coder #-1", "coder #-1", 0, false},
		{"coder #abc", "coder #abc", 0, false},
		{"", "", 0, false},
	}
	for _, tc := range cases {
		b, n, ok := SplitTabCounter(tc.in)
		if b != tc.wantB || n != tc.wantN || ok != tc.wantHas {
			t.Errorf("SplitTabCounter(%q) = (%q, %d, %t), want (%q, %d, %t)", tc.in, b, n, ok, tc.wantB, tc.wantN, tc.wantHas)
		}
	}
}

func TestNextCycleTabName(t *testing.T) {
	t.Parallel()
	if got := NextCycleTabName("", "coordinator", 1); got != "coordinator #2" {
		t.Errorf("blank seq=1: got %q, want coordinator #2", got)
	}
	if got := NextCycleTabName("", "coder-1", 4); got != "coder-1 #4" {
		t.Errorf("blank seq=4: got %q, want coder-1 #4", got)
	}
	if got := NextCycleTabName("custom-name", "coder-1", 1); got != "custom-name #2" {
		t.Errorf("custom no counter: got %q, want custom-name #2", got)
	}
	if got := NextCycleTabName("custom-name #3", "coder-1", 10); got != "custom-name #4" {
		t.Errorf("custom with counter: got %q, want custom-name #4", got)
	}
}

func TestSetTabNameDoc(t *testing.T) {
	t.Parallel()
	doc := `{
		"spaces": [{
			"id": "sp1",
			"tabs": [
				{"id": "tab-a", "name": "", "root": {"id": "ra", "type": "row", "children": [{"id": "pa", "type": "block", "content": {"terminal": "t1"}}]}},
				{"id": "tab-b", "name": "keep", "root": {"id": "rb", "type": "row", "children": [{"id": "pb", "type": "block", "content": {"terminal": "t2"}}]}}
			]
		}]
	}`

	// In-place update without reordering.
	updated, changed, err := SetTabNameDoc([]byte(doc), "sp1", "t2", func(string) string { return "worker #1" })
	if err != nil || !changed {
		t.Fatalf("SetTabNameDoc update: changed=%t err=%v", changed, err)
	}
	var parsed map[string]any
	_ = json.Unmarshal(updated, &parsed)
	tabs := parsed["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
	if tabs[0].(map[string]any)["id"] != "tab-a" || tabs[1].(map[string]any)["name"] != "worker #1" {
		t.Fatalf("unexpected tabs after rename: %v", tabs)
	}

	// No-op when unchanged.
	_, changed2, err := SetTabNameDoc(updated, "sp1", "t2", func(existing string) string { return existing })
	if err != nil || changed2 {
		t.Fatalf("expected no-op when unchanged, got changed=%t err=%v", changed2, err)
	}

	// Appends adopt tab when absent.
	appended, changed3, err := SetTabNameDoc(updated, "sp1", "t9", func(string) string { return "new #1" })
	if err != nil || !changed3 {
		t.Fatalf("expected append, got changed=%t err=%v", changed3, err)
	}
	_ = json.Unmarshal(appended, &parsed)
	tabs = parsed["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)
	if len(tabs) != 3 || tabs[2].(map[string]any)["id"] != "adopt:tb:t9" || tabs[2].(map[string]any)["name"] != "new #1" {
		t.Fatalf("unexpected appended tab: %v", tabs)
	}
}

func TestPinAndReplaceWithName_UpdatesNameWithoutMove(t *testing.T) {
	t.Parallel()
	doc := `{
		"spaces": [{
			"id": "sp1",
			"tabs": [
				{"id": "tab-orch", "name": "coordinator #1", "root": {"id": "ro", "type": "row", "children": [{"id": "po", "type": "block", "content": {"terminal": "t1"}}]}}
			]
		}]
	}`
	got, changed, err := pinTabLeftWithName([]byte(doc), "sp1", "t1", "", func(existing string) string {
		return NextCycleTabName(existing, "coordinator", 2)
	})
	if err != nil || !changed {
		t.Fatalf("pinTabLeftWithName: changed=%t err=%v", changed, err)
	}
	var parsed map[string]any
	_ = json.Unmarshal(got, &parsed)
	name := parsed["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)[0].(map[string]any)["name"]
	if name != "coordinator #2" {
		t.Fatalf("got name %v, want coordinator #2", name)
	}

	got2, changed2, err := replaceTabWithName(got, "sp1", "t1", "t1", func(existing string) string {
		return NextCycleTabName(existing, "coordinator", 3)
	})
	if err != nil || !changed2 {
		t.Fatalf("replaceTabWithName: changed=%t err=%v", changed2, err)
	}
	_ = json.Unmarshal(got2, &parsed)
	name2 := parsed["spaces"].([]any)[0].(map[string]any)["tabs"].([]any)[0].(map[string]any)["name"]
	if name2 != "coordinator #3" {
		t.Fatalf("got name %v, want coordinator #3", name2)
	}
}

func TestCreateSpaceDoc(t *testing.T) {
	t.Parallel()
	baseDoc := `{
		"extra_top": "keep",
		"spaces": [
			{"id": "sp1", "folder": "/tmp/a", "name": "existing", "tabs": []}
		]
	}`

	t.Run("generates sp<32-hex> id and preserves existing fields", func(t *testing.T) {
		t.Parallel()
		got, id, err := CreateSpaceDoc([]byte(baseDoc), "", "  feature-x  ")
		if err != nil {
			t.Fatalf("CreateSpaceDoc() error: %v", err)
		}
		if len(id) != 34 || id[:2] != "sp" {
			t.Fatalf("generated id = %q, want sp<32-hex>", id)
		}
		for _, ch := range id[2:] {
			if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f')) {
				t.Fatalf("generated id %q contains non-lowercase-hex char %q", id, ch)
			}
		}
		var doc map[string]any
		if err := json.Unmarshal(got, &doc); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if doc["extra_top"] != "keep" {
			t.Errorf("lost top-level unknown field: %v", doc["extra_top"])
		}
		spaces := doc["spaces"].([]any)
		if len(spaces) != 2 {
			t.Fatalf("got %d spaces, want 2", len(spaces))
		}
		if spaces[0].(map[string]any)["id"] != "sp1" {
			t.Errorf("existing space altered: %v", spaces[0])
		}
		created := spaces[1].(map[string]any)
		if created["id"] != id || created["name"] != "feature-x" || created["folder"] != "" {
			t.Errorf("unexpected created space: %#v", created)
		}
		tabs, ok := created["tabs"].([]any)
		if !ok || len(tabs) != 0 {
			t.Errorf("created tabs = %#v, want empty []any{}", created["tabs"])
		}
	})

	t.Run("explicit id", func(t *testing.T) {
		t.Parallel()
		got, id, err := CreateSpaceDoc([]byte(baseDoc), "spcustom", "alpha")
		if err != nil {
			t.Fatalf("CreateSpaceDoc() error: %v", err)
		}
		if id != "spcustom" {
			t.Fatalf("id = %q, want spcustom", id)
		}
		var doc map[string]any
		_ = json.Unmarshal(got, &doc)
		created := doc["spaces"].([]any)[1].(map[string]any)
		if created["id"] != "spcustom" || created["name"] != "alpha" {
			t.Fatalf("unexpected space: %#v", created)
		}
	})

	t.Run("rejects empty name and duplicate id", func(t *testing.T) {
		t.Parallel()
		if _, _, err := CreateSpaceDoc([]byte(baseDoc), "", "   "); err == nil {
			t.Errorf("expected error for whitespace name")
		}
		if _, _, err := CreateSpaceDoc([]byte(baseDoc), "sp1", "dup"); err == nil {
			t.Errorf("expected error for duplicate spaceID")
		}
		if _, _, err := CreateSpaceDoc([]byte(`{}`), "", "no-spaces"); err == nil {
			t.Errorf("expected error for missing spaces array")
		}
	})
}

func TestCreateSpace_RetriesOnVersionConflict(t *testing.T) {
	t.Parallel()
	step := 0
	var firstSetID string
	fr := &fakeStdinRunner{
		reply: func(stdin []byte, args []string) ([]byte, []byte, int, error) {
			var req rpcRequest
			if err := json.Unmarshal(stdin, &req); err != nil {
				t.Fatalf("unmarshal req: %v", err)
			}
			step++
			switch req.Method {
			case "doc.get":
				ver := 10
				if step > 2 {
					ver = 11
				}
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"version": ver,
						"value": map[string]any{
							"spaces": []any{},
						},
					},
				}
				b, _ := json.Marshal(resp)
				return append(b, '\n'), nil, 0, nil
			case "doc.set":
				params := req.Params.(map[string]any)
				val := params["value"].(map[string]any)
				spID := val["spaces"].([]any)[0].(map[string]any)["id"].(string)
				if step == 2 {
					firstSetID = spID
					resp := map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error": map[string]any{
							"code":    -32009,
							"message": "version conflict: expected 11",
						},
					}
					b, _ := json.Marshal(resp)
					return append(b, '\n'), nil, 0, nil
				}
				if spID != firstSetID {
					t.Errorf("retry changed generated ID: got %q, want %q", spID, firstSetID)
				}
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"version": 12},
				}
				b, _ := json.Marshal(resp)
				return append(b, '\n'), nil, 0, nil
			default:
				t.Fatalf("unexpected method: %s", req.Method)
				return nil, nil, 1, nil
			}
		},
	}

	gotID, err := CreateSpace(context.Background(), New(fr), "", "new-space")
	if err != nil {
		t.Fatalf("CreateSpace() error: %v", err)
	}
	if gotID != firstSetID || len(gotID) != 34 {
		t.Fatalf("gotID = %q, firstSetID = %q", gotID, firstSetID)
	}
	if len(fr.calls) != 4 {
		t.Fatalf("got %d RPC calls, want 4", len(fr.calls))
	}
}

func TestSetTabName_RetriesOnCASVersionMismatch(t *testing.T) {
	t.Parallel()
	getCalls := 0
	setCalls := 0
	fr := &fakeStdinRunner{
		reply: func(stdin []byte, args []string) ([]byte, []byte, int, error) {
			var req rpcRequest
			if err := json.Unmarshal(stdin, &req); err != nil {
				t.Fatalf("unmarshal req: %v", err)
			}
			switch req.Method {
			case "doc.get":
				getCalls++
				ver := 9
				if getCalls > 1 {
					ver = 10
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
											"root": map[string]any{"id": "r1", "type": "row", "children": []any{map[string]any{"id": "p1", "type": "block", "content": map[string]any{"terminal": "t121"}}}},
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
				setCalls++
				if setCalls == 1 {
					resp := map[string]any{
						"jsonrpc": "2.0",
						"id":      req.ID,
						"error": map[string]any{
							"code":    -32000,
							"message": `document "herdr-app" is at version 10, not 9`,
						},
					}
					b, _ := json.Marshal(resp)
					return append(b, '\n'), nil, 0, nil
				}
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result":  map[string]any{"version": 11},
				}
				b, _ := json.Marshal(resp)
				return append(b, '\n'), nil, 0, nil
			default:
				t.Fatalf("unexpected method: %s", req.Method)
				return nil, nil, 1, nil
			}
		},
	}

	changed, err := SetTabName(context.Background(), New(fr), "sp1", "t121", func(string) string {
		return "coder-1 #1"
	})
	if err != nil {
		t.Fatalf("SetTabName() unexpected error: %v", err)
	}
	if !changed {
		t.Fatalf("changed = false, want true")
	}
	if getCalls != 2 || setCalls != 2 {
		t.Fatalf("got getCalls=%d setCalls=%d, want 2 and 2", getCalls, setCalls)
	}
}

func TestSetTabName_DoesNotRetryOnNonCASError(t *testing.T) {
	t.Parallel()
	getCalls := 0
	setCalls := 0
	fr := &fakeStdinRunner{
		reply: func(stdin []byte, args []string) ([]byte, []byte, int, error) {
			var req rpcRequest
			if err := json.Unmarshal(stdin, &req); err != nil {
				t.Fatalf("unmarshal req: %v", err)
			}
			switch req.Method {
			case "doc.get":
				getCalls++
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"version": 9,
						"value": map[string]any{
							"spaces": []any{
								map[string]any{
									"id": "sp1",
									"tabs": []any{
										map[string]any{
											"id":   "tab-1",
											"name": "",
											"root": map[string]any{"id": "r1", "type": "row", "children": []any{map[string]any{"id": "p1", "type": "block", "content": map[string]any{"terminal": "t121"}}}},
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
				setCalls++
				resp := map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error": map[string]any{
						"code":    -32000,
						"message": "permission denied",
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

	_, err := SetTabName(context.Background(), New(fr), "sp1", "t121", func(string) string {
		return "coder-1 #1"
	})
	if err == nil {
		t.Fatalf("SetTabName() expected error, got nil")
	}
	if getCalls != 1 || setCalls != 1 {
		t.Fatalf("got getCalls=%d setCalls=%d, want 1 and 1 (no wasted retry)", getCalls, setCalls)
	}
}

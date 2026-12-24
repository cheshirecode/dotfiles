package hc

import (
	"context"
	"reflect"
	"testing"
)

type fakeRunner struct {
	calls []fakeCall
	reply func(args []string) ([]byte, []byte, int, error)
}

type fakeCall struct {
	dir  string
	args []string
}

func (f *fakeRunner) Run(_ context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	copied := append([]string{}, args...)
	f.calls = append(f.calls, fakeCall{dir: dir, args: copied})
	return f.reply(copied)
}

func TestClient_ServerStatus(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return []byte(`{"version":"0.1.23"}`), nil, 0, nil
		},
	}
	status, err := New(fr).ServerStatus(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if status.Version != "0.1.23" {
		t.Fatalf("got version %q, want 0.1.23", status.Version)
	}
	want := []string{"server", "status", "--json"}
	if !reflect.DeepEqual(fr.calls[0].args, want) {
		t.Fatalf("got args %v, want %v", fr.calls[0].args, want)
	}
}

func TestClient_RunBuildsAtomicLabels(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return []byte(`{"address":"t1","name":"fl0-coder-1","state":"live"}`), nil, 0, nil
		},
	}
	term, err := New(fr).Run(context.Background(), RunOptions{
		Name:          "fl0-coder-1",
		Cwd:           "/repo with spaces",
		On:            "vps",
		Parent:        "t0",
		OutliveParent: true,
		Labels:        []string{"fleet=1", "fleet.gen=1", "fleet.lane=fleet-coder"},
		Template:      "fleet-coder",
		Task:          "do the thing",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if term.Address != "t1" {
		t.Fatalf("got address %q, want t1", term.Address)
	}
	want := []string{
		"run", "--bg", "--json",
		"--name", "fl0-coder-1",
		"--label", "fleet=1",
		"--label", "fleet.gen=1",
		"--label", "fleet.lane=fleet-coder",
		"--cwd", "/repo with spaces",
		"--on", "vps",
		"--parent", "t0",
		"--outlive-parent",
		"fleet-coder",
		"do the thing",
	}
	if !reflect.DeepEqual(fr.calls[0].args, want) {
		t.Fatalf("got args %v\nwant %v", fr.calls[0].args, want)
	}
}

func TestClient_ErrorUsesStderr(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return nil, []byte("boom\n"), 1, nil
		},
	}
	_, err := New(fr).Read(context.Background(), "t1", 20)
	if err == nil || err.Error() != "hc read: boom" {
		t.Fatalf("got err %v, want 'hc read: boom'", err)
	}
}

func TestClient_ListEmptySliceNotNil(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return []byte(`{}`), nil, 0, nil
		},
	}
	terms, err := New(fr).List(context.Background(), true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if terms == nil || len(terms) != 0 {
		t.Fatalf("got %#v, want non-nil empty slice", terms)
	}
	want := []string{"ls", "--json", "--all"}
	if !reflect.DeepEqual(fr.calls[0].args, want) {
		t.Fatalf("got args %v, want %v", fr.calls[0].args, want)
	}
}

func TestStatus_UnmarshalJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		payload   string
		wantAgent string
		wantSt    *Status
		wantErr   bool
	}{
		{
			name:      "hc ls string status and agent field",
			payload:   `{"address":"t1","status":"working","agent":"antigravity"}`,
			wantAgent: "antigravity",
			wantSt:    &Status{State: "working"},
		},
		{
			name:    "hc get object status",
			payload: `{"address":"t2","status":{"app":"antigravity","state":"working","title":"running tests"}}`,
			wantSt:  &Status{App: "antigravity", State: "working", Title: "running tests"},
		},
		{
			name:    "null status",
			payload: `{"address":"t3","status":null}`,
			wantSt:  nil,
		},
		{
			name:    "invalid status type returns error",
			payload: `{"address":"t4","status":123}`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fr := &fakeRunner{
				reply: func(args []string) ([]byte, []byte, int, error) {
					if args[0] == "ls" {
						return []byte(`{"terminals":[` + tc.payload + `]}`), nil, 0, nil
					}
					return []byte(tc.payload), nil, 0, nil
				},
			}
			terms, err := New(fr).List(context.Background(), false)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for payload %s", tc.payload)
				}
				return
			}
			if err != nil {
				t.Fatalf("List() unexpected error: %v", err)
			}
			if len(terms) != 1 {
				t.Fatalf("got %d terminals, want 1", len(terms))
			}
			if terms[0].Agent != tc.wantAgent {
				t.Errorf("Agent = %q, want %q", terms[0].Agent, tc.wantAgent)
			}
			if !reflect.DeepEqual(terms[0].Status, tc.wantSt) {
				t.Errorf("Status = %+v, want %+v", terms[0].Status, tc.wantSt)
			}

			got, _, err := New(fr).Get(context.Background(), "t1")
			if err != nil {
				t.Fatalf("Get() unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got.Status, tc.wantSt) {
				t.Errorf("Get() Status = %+v, want %+v", got.Status, tc.wantSt)
			}
		})
	}
}

func TestTerminal_DieWithParentUnmarshal(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		payload string
		wantNil bool
		wantVal bool
	}{
		{name: "true", payload: `{"address":"t1","die_with_parent":true}`, wantNil: false, wantVal: true},
		{name: "false", payload: `{"address":"t2","die_with_parent":false}`, wantNil: false, wantVal: false},
		{name: "omitted", payload: `{"address":"t3"}`, wantNil: true, wantVal: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fr := &fakeRunner{
				reply: func(_ []string) ([]byte, []byte, int, error) {
					return []byte(tc.payload), nil, 0, nil
				},
			}
			got, _, err := New(fr).Get(context.Background(), "t1")
			if err != nil {
				t.Fatalf("Get() unexpected error: %v", err)
			}
			if (got.DieWithParent == nil) != tc.wantNil {
				t.Fatalf("DieWithParent nil=%v, want %v", got.DieWithParent == nil, tc.wantNil)
			}
			if got.DiesWithParent() != tc.wantVal {
				t.Fatalf("DiesWithParent()=%v, want %v", got.DiesWithParent(), tc.wantVal)
			}
		})
	}
}

func TestClient_RunNoParentOmitsParent(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return []byte(`{"address":"t2","name":"fl1-coder-1","state":"live"}`), nil, 0, nil
		},
	}
	_, err := New(fr).Run(context.Background(), RunOptions{
		Name:          "fl1-coder-1",
		Parent:        "t0",
		NoParent:      true,
		OutliveParent: true,
		Template:      "fleet-coder",
		Task:          "work",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{
		"run", "--bg", "--json",
		"--name", "fl1-coder-1",
		"--no-parent",
		"--outlive-parent",
		"fleet-coder",
		"work",
	}
	if !reflect.DeepEqual(fr.calls[0].args, want) {
		t.Fatalf("got args %v\nwant %v", fr.calls[0].args, want)
	}
}

func TestClient_Label(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return nil, nil, 0, nil
		},
	}
	if err := New(fr).Label(context.Background(), "t9"); err != nil {
		t.Fatalf("empty Label() unexpected error: %v", err)
	}
	if len(fr.calls) != 0 {
		t.Fatalf("expected 0 calls for empty labels, got %v", fr.calls)
	}
	if err := New(fr).Label(context.Background(), "t9", "fleet.parent_lineage=lin-orch", "fleet.note="); err != nil {
		t.Fatalf("Label() unexpected error: %v", err)
	}
	want := []string{"label", "t9", "fleet.parent_lineage=lin-orch", "fleet.note="}
	if !reflect.DeepEqual(fr.calls[0].args, want) {
		t.Fatalf("got args %v, want %v", fr.calls[0].args, want)
	}
}

func TestClient_StartCommand(t *testing.T) {
	t.Parallel()
	fr := &fakeRunner{
		reply: func(_ []string) ([]byte, []byte, int, error) {
			return []byte(`{"address":"t50","name":"tests","state":"live"}`), nil, 0, nil
		},
	}
	if _, err := New(fr).StartCommand(context.Background(), CommandOptions{}); err == nil {
		t.Fatal("expected error for empty argv")
	}
	term, err := New(fr).StartCommand(context.Background(), CommandOptions{
		Name:          "tests",
		Cwd:           "/repo",
		On:            "box2",
		NoParent:      true,
		OutliveParent: true,
		Labels:        []string{"fleet.kind=cmd", "herdr.space=sp1"},
		Argv:          []string{"go", "test", "./..."},
	})
	if err != nil {
		t.Fatalf("StartCommand() unexpected error: %v", err)
	}
	if term.Address != "t50" {
		t.Fatalf("Address = %q, want t50", term.Address)
	}
	want := []string{
		"run", "--bg", "--json",
		"--name", "tests",
		"--label", "fleet.kind=cmd",
		"--label", "herdr.space=sp1",
		"--cwd", "/repo",
		"--on", "box2",
		"--no-parent",
		"--outlive-parent",
		"--",
		"go", "test", "./...",
	}
	if !reflect.DeepEqual(fr.calls[0].args, want) {
		t.Fatalf("got args %v\nwant %v", fr.calls[0].args, want)
	}
}

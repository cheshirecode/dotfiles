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

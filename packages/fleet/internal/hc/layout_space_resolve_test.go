package hc

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestResolveSpaceID(t *testing.T) {
	t.Parallel()

	spaces := []SpaceInfo{
		{ID: "sp_dotfiles", Name: "", Folder: "/home/user/projects/dotfiles"},
		{ID: "sp_personal", Name: "personal-tasks", Folder: ""},
		{ID: "sp_worklog", Name: "worklog", Folder: ""},
		{ID: "sp_dup1", Name: "dup-name", Folder: ""},
		{ID: "sp_dup2", Name: "dup-name", Folder: ""},
	}

	t.Run("unique name match", func(t *testing.T) {
		got, err := ResolveSpaceID(spaces, "personal-tasks")
		if err != nil {
			t.Fatalf("ResolveSpaceID(personal-tasks): %v", err)
		}
		if got != "sp_personal" {
			t.Fatalf("got %q, want sp_personal", got)
		}
	})

	t.Run("unique worklog name match", func(t *testing.T) {
		got, err := ResolveSpaceID(spaces, "worklog")
		if err != nil {
			t.Fatalf("ResolveSpaceID(worklog): %v", err)
		}
		if got != "sp_worklog" {
			t.Fatalf("got %q, want sp_worklog", got)
		}
	})

	t.Run("folder basename match when name is empty", func(t *testing.T) {
		got, err := ResolveSpaceID(spaces, "dotfiles")
		if err != nil {
			t.Fatalf("ResolveSpaceID(dotfiles): %v", err)
		}
		if got != "sp_dotfiles" {
			t.Fatalf("got %q, want sp_dotfiles", got)
		}
	})

	t.Run("zero matches fails closed", func(t *testing.T) {
		_, err := ResolveSpaceID(spaces, "does-not-exist")
		if err == nil {
			t.Fatal("expected error for missing space, got nil")
		}
		if !strings.Contains(err.Error(), "not found") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("duplicate names fail closed", func(t *testing.T) {
		_, err := ResolveSpaceID(spaces, "dup-name")
		if err == nil {
			t.Fatal("expected error for duplicate space names, got nil")
		}
		if !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(err.Error(), "sp_dup1") || !strings.Contains(err.Error(), "sp_dup2") {
			t.Fatalf("expected both duplicate IDs in error, got: %v", err)
		}
	})
}

func TestResolveSpace(t *testing.T) {
	t.Parallel()

	doc := `{
		"spaces": [
			{"id": "sp_personal", "name": "personal-tasks", "folder": ""},
			{"id": "sp_dup1", "name": "shared", "folder": ""},
			{"id": "sp_dup2", "name": "shared", "folder": ""}
		]
	}`

	mkClient := func() (*Client, *fakeStdinRunner) {
		runner := &fakeStdinRunner{
			reply: func(stdin []byte, _ []string) ([]byte, []byte, int, error) {
				var req rpcRequest
				_ = json.Unmarshal(stdin, &req)
				resp := rpcResponse{
					JSONRPC: "2.0",
					ID:      req.ID,
					Result:  json.RawMessage(`{"version":1,"value":` + doc + `}`),
				}
				b, _ := json.Marshal(resp)
				return b, nil, 0, nil
			},
		}
		return New(runner), runner
	}

	t.Run("raw sp ID skips DocGet", func(t *testing.T) {
		client, runner := mkClient()
		got, err := ResolveSpace(context.Background(), client, "sp123abc")
		if err != nil {
			t.Fatalf("ResolveSpace(sp123abc): %v", err)
		}
		if got != "sp123abc" {
			t.Fatalf("got %q, want sp123abc", got)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("expected 0 RPC calls for raw ID, got %d", len(runner.calls))
		}
	})

	t.Run("name resolves via DocGet", func(t *testing.T) {
		client, runner := mkClient()
		got, err := ResolveSpace(context.Background(), client, "personal-tasks")
		if err != nil {
			t.Fatalf("ResolveSpace(personal-tasks): %v", err)
		}
		if got != "sp_personal" {
			t.Fatalf("got %q, want sp_personal", got)
		}
		if len(runner.calls) != 1 {
			t.Fatalf("expected 1 RPC call, got %d", len(runner.calls))
		}
	})

	t.Run("duplicate name via DocGet fails closed", func(t *testing.T) {
		client, _ := mkClient()
		_, err := ResolveSpace(context.Background(), client, "shared")
		if err == nil {
			t.Fatal("expected error for duplicate space name, got nil")
		}
		if !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

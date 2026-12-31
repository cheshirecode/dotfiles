package serve

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestRedactTextStaticTokens(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"github pat", "token ghp_0123456789abcdefXYZ in log", "token [REDACTED:TOKEN] in log"},
		{"github app", "gho_0123456789abcdef", "[REDACTED:TOKEN]"},
		{"fine-grained pat", "github_pat_0123456789abcdefABCDEF", "[REDACTED:TOKEN]"},
		{"openai style", "key sk-proj-0123456789abcdefg", "key [REDACTED:TOKEN]"},
		{"google style", "AIzaSyABCDEF0123456789-_abcdEF", "[REDACTED:TOKEN]"},
		{"slack style", "xoxb-0123456789abcdef", "[REDACTED:TOKEN]"},
		{"bearer header", "Authorization: Bearer abcdef0123456789", "Authorization: Bearer [REDACTED:TOKEN]"},
		{
			"pem block",
			"-----BEGIN RSA PRIVATE KEY-----\nMIIEowABC\n-----END RSA PRIVATE KEY-----",
			"[REDACTED:PEM_KEY]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := RedactText(tc.in, "sesssiontoken0000ff"); got != tc.want {
				t.Fatalf("RedactText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestRedactTextSessionTokenScrub(t *testing.T) {
	t.Parallel()
	sum := sha256.Sum256(nil)
	token := hex.EncodeToString(sum[:])
	in := "url http://127.0.0.1:8787/?t=" + token + " and bare " + token
	got := RedactText(in, token)
	if strings.Contains(got, token) {
		t.Fatalf("session token leaked: %q", got)
	}
	if !strings.Contains(got, redactedSessionToken) {
		t.Fatalf("session token placeholder missing: %q", got)
	}
}

func TestRedactTextEnvSecrets(t *testing.T) {
	t.Setenv("MY_API_KEY", "supersecret-env-value-42")
	got := RedactText("connecting with supersecret-env-value-42 now", "sesssiontoken0000ff")
	if strings.Contains(got, "supersecret-env-value-42") {
		t.Fatalf("env secret leaked: %q", got)
	}
}

func TestRedactTextPreservesProse(t *testing.T) {
	t.Parallel()
	in := "fl2-coder-4 is working on packages/fleet at gen 2 with 64200 tokens"
	if got := RedactText(in, "sesssiontoken0000ff"); got != in {
		t.Fatalf("prose altered: got %q want %q", got, in)
	}
}

func TestRedactSnapshotScrubsFreeText(t *testing.T) {
	t.Parallel()
	token := "deadbeefcafe0123456789abcdef0123"
	snap := &DashboardSnapshot{
		BuildID: "abc123",
		Station: StationView{Socket: "/tmp/x", Detail: "Bearer abcdef0123456789"},
		Sessions: []SessionView{{
			Name:   "fl0-x",
			Keeper: KeeperView{LastError: "ghp_0123456789abcdefXYZ in " + token},
		}},
		Board: BoardView{Cards: []BoardCardView{{Title: "hold ghp_0123456789abcdefXYZ"}}},
	}
	RedactSnapshot(snap, token)
	if strings.Contains(snap.Station.Detail, "abcdef0123456789") {
		t.Fatalf("bearer leaked in station detail: %q", snap.Station.Detail)
	}
	if strings.Contains(snap.Sessions[0].Keeper.LastError, "ghp_") ||
		strings.Contains(snap.Sessions[0].Keeper.LastError, token) {
		t.Fatalf("secret leaked in keeper last_error: %q", snap.Sessions[0].Keeper.LastError)
	}
	if strings.Contains(snap.Board.Cards[0].Title, "ghp_") {
		t.Fatalf("secret leaked in card title: %q", snap.Board.Cards[0].Title)
	}
	// Non-secret identity fields survive so the UI stays useful.
	if snap.Sessions[0].Name != "fl0-x" {
		t.Fatalf("session name must not be redacted: %q", snap.Sessions[0].Name)
	}
}

func TestRedactSnapshotNilSafe(t *testing.T) {
	t.Parallel()
	RedactSnapshot(nil, "whatever") // must not panic
}

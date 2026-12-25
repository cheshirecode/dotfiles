package mail

import (
	"fmt"
	"strings"
	"testing"
)

func TestBodySizeConstants(t *testing.T) {
	t.Parallel()
	if SoftBodyWarnLimit != 512 {
		t.Fatalf("SoftBodyWarnLimit = %d, want 512", SoftBodyWarnLimit)
	}
	if DefaultMaxBodyLimit != 1024 {
		t.Fatalf("DefaultMaxBodyLimit = %d, want 1024", DefaultMaxBodyLimit)
	}
}

func TestCheckBodySize_Boundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		size      int
		allowLong bool
		wantWarn  bool
		wantErr   bool
		warnSub   []string
		errSub    []string
	}{
		{
			name:      "empty allowLong=false",
			size:      0,
			allowLong: false,
		},
		{
			name:      "empty allowLong=true",
			size:      0,
			allowLong: true,
		},
		{
			name:      "512B allowLong=false",
			size:      SoftBodyWarnLimit,
			allowLong: false,
		},
		{
			name:      "512B allowLong=true",
			size:      SoftBodyWarnLimit,
			allowLong: true,
		},
		{
			name:      "513B allowLong=false warns with pointer hint",
			size:      SoftBodyWarnLimit + 1,
			allowLong: false,
			wantWarn:  true,
			warnSub:   []string{"513", "/tmp/", "worklog-memory"},
		},
		{
			name:      "513B allowLong=true warns with pointer hint",
			size:      SoftBodyWarnLimit + 1,
			allowLong: true,
			wantWarn:  true,
			warnSub:   []string{"513", "/tmp/", "worklog-memory"},
		},
		{
			name:      "1024B allowLong=false warns with pointer hint",
			size:      DefaultMaxBodyLimit,
			allowLong: false,
			wantWarn:  true,
			warnSub:   []string{"1024", "/tmp/", "worklog-memory"},
		},
		{
			name:      "1024B allowLong=true warns with pointer hint",
			size:      DefaultMaxBodyLimit,
			allowLong: true,
			wantWarn:  true,
			warnSub:   []string{"1024", "/tmp/", "worklog-memory"},
		},
		{
			name:      "1025B allowLong=false errors with pointer and allow-long hint",
			size:      DefaultMaxBodyLimit + 1,
			allowLong: false,
			wantErr:   true,
			errSub:    []string{"1025", "/tmp/", "worklog-memory", "--allow-long"},
		},
		{
			name:      "1025B allowLong=true warns instead of error",
			size:      DefaultMaxBodyLimit + 1,
			allowLong: true,
			wantWarn:  true,
			warnSub:   []string{"1025", "/tmp/", "worklog-memory"},
		},
		{
			name:      "MaxBodySize allowLong=false errors with allow-long hint",
			size:      MaxBodySize,
			allowLong: false,
			wantErr:   true,
			errSub:    []string{fmt.Sprint(MaxBodySize), "/tmp/", "worklog-memory", "--allow-long"},
		},
		{
			name:      "MaxBodySize allowLong=true warns instead of error",
			size:      MaxBodySize,
			allowLong: true,
			wantWarn:  true,
			warnSub:   []string{fmt.Sprint(MaxBodySize), "/tmp/", "worklog-memory"},
		},
		{
			name:      "MaxBodySize+1 allowLong=false hard errors",
			size:      MaxBodySize + 1,
			allowLong: false,
			wantErr:   true,
			errSub:    []string{fmt.Sprint(MaxBodySize + 1), fmt.Sprint(MaxBodySize)},
		},
		{
			name:      "MaxBodySize+1 allowLong=true still hard errors",
			size:      MaxBodySize + 1,
			allowLong: true,
			wantErr:   true,
			errSub:    []string{fmt.Sprint(MaxBodySize + 1), fmt.Sprint(MaxBodySize)},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := strings.Repeat("a", tc.size)
			warn, err := CheckBodySize(body, tc.allowLong)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("CheckBodySize(%d, %v) err = nil, want error", tc.size, tc.allowLong)
				}
				if warn != "" {
					t.Fatalf("CheckBodySize(%d, %v) warn = %q, want empty on error", tc.size, tc.allowLong, warn)
				}
				for _, sub := range tc.errSub {
					if !strings.Contains(err.Error(), sub) {
						t.Errorf("CheckBodySize(%d, %v) err = %q, want substring %q", tc.size, tc.allowLong, err.Error(), sub)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckBodySize(%d, %v) unexpected err: %v", tc.size, tc.allowLong, err)
			}
			if tc.wantWarn && warn == "" {
				t.Fatalf("CheckBodySize(%d, %v) warn = empty, want warning", tc.size, tc.allowLong)
			}
			if !tc.wantWarn && warn != "" {
				t.Fatalf("CheckBodySize(%d, %v) warn = %q, want empty", tc.size, tc.allowLong, warn)
			}
			for _, sub := range tc.warnSub {
				if !strings.Contains(warn, sub) {
					t.Errorf("CheckBodySize(%d, %v) warn = %q, want substring %q", tc.size, tc.allowLong, warn, sub)
				}
			}
		})
	}
}

func TestStoreBody_RefContract(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	// Exceeding InlineBodyLimit returns a non-empty, loadable ref.
	longBody := strings.Repeat("x", InlineBodyLimit+25)
	ref, err := StoreBody(stateDir, longBody)
	if err != nil {
		t.Fatalf("StoreBody(long) unexpected error: %v", err)
	}
	if ref == "" {
		t.Fatalf("StoreBody(long) returned empty ref without error")
	}
	got, err := LoadBody(stateDir, ref)
	if err != nil {
		t.Fatalf("LoadBody(%q) unexpected error: %v", ref, err)
	}
	if got != longBody {
		t.Fatalf("LoadBody(%q) len = %d, want %d", ref, len(got), len(longBody))
	}

	// Exceeding MaxBodySize fails hard and returns an empty ref.
	tooBig := strings.Repeat("y", MaxBodySize+1)
	ref, err = StoreBody(stateDir, tooBig)
	if err == nil {
		t.Fatalf("StoreBody(MaxBodySize+1) expected error, got ref %q", ref)
	}
	if ref != "" {
		t.Fatalf("StoreBody(MaxBodySize+1) returned ref %q on error, want empty", ref)
	}
}

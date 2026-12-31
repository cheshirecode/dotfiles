package station

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDispatchLedger_ClaimDuplicateExpiryAndComplete(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dispatch-ledger.json")
	now := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	ledger := NewDispatchLedger(DispatchLedgerOptions{
		StatePath:  path,
		LeaseTTL:   2 * time.Minute,
		MaxEntries: 16,
		Now:        clock,
	})
	key := DispatchKey{
		LaneID:        "lane-coder",
		TerminalState: "done",
		ItemID:        "item-42",
		HeadSHA:       "abc1234",
	}

	// 1. First claim succeeds.
	ok, err := ledger.Claim(key, "orch-1")
	if err != nil || !ok {
		t.Fatalf("first Claim = (%v, %v), want (true, nil)", ok, err)
	}

	// 2. Duplicate claim while leased is rejected.
	now = now.Add(30 * time.Second)
	ok, err = ledger.Claim(key, "orch-2")
	if err != nil || ok {
		t.Fatalf("duplicate Claim while leased = (%v, %v), want (false, nil)", ok, err)
	}

	// 3. Different key tuple field is claimed independently.
	other := key
	other.HeadSHA = "def5678"
	ok, err = ledger.Claim(other, "orch-1")
	if err != nil || !ok {
		t.Fatalf("distinct HeadSHA Claim = (%v, %v), want (true, nil)", ok, err)
	}

	// 4. Reload persists active lease and rejects duplicate delivery.
	reloaded := NewDispatchLedger(DispatchLedgerOptions{
		StatePath:  path,
		LeaseTTL:   2 * time.Minute,
		MaxEntries: 16,
		Now:        clock,
	})
	ok, err = reloaded.Claim(key, "orch-2")
	if err != nil || ok {
		t.Fatalf("reloaded duplicate Claim while leased = (%v, %v), want (false, nil)", ok, err)
	}

	// 5. After lease expiry, reclaim succeeds.
	now = now.Add(2 * time.Minute)
	ok, err = reloaded.Claim(key, "orch-2")
	if err != nil || !ok {
		t.Fatalf("Claim after lease expiry = (%v, %v), want (true, nil)", ok, err)
	}
	entry, found, err := reloaded.Get(key)
	if err != nil || !found || entry.Owner != "orch-2" {
		t.Fatalf("Get after reclaim = (%+v, %v, %v), want owner=orch-2", entry, found, err)
	}

	// 6. Complete suppresses reclaim even well past the lease TTL and across reload.
	if err := reloaded.Complete(key); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	now = now.Add(24 * time.Hour)
	reloaded2 := NewDispatchLedger(DispatchLedgerOptions{
		StatePath:  path,
		LeaseTTL:   2 * time.Minute,
		MaxEntries: 16,
		Now:        clock,
	})
	ok, err = reloaded2.Claim(key, "orch-3")
	if err != nil || ok {
		t.Fatalf("Claim after Complete + reload = (%v, %v), want (false, nil)", ok, err)
	}

	// 7. Release frees an active lease, but preserves completed entries.
	if err := reloaded2.Release(key); err != nil {
		t.Fatalf("Release completed key: %v", err)
	}
	if _, found, err := reloaded2.Get(key); err != nil || !found {
		t.Fatalf("completed key must not be deleted by Release: found=%v err=%v", found, err)
	}
	ok, err = reloaded2.Claim(other, "orch-2")
	if err != nil || !ok {
		t.Fatalf("Claim expired other = (%v, %v), want (true, nil)", ok, err)
	}
	if err := reloaded2.Release(other); err != nil {
		t.Fatalf("Release leased other: %v", err)
	}
	ok, err = reloaded2.Claim(other, "orch-3")
	if err != nil || !ok {
		t.Fatalf("Claim immediately after Release = (%v, %v), want (true, nil)", ok, err)
	}
}

func TestDispatchLedger_EvictionAtCapacity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dispatch-ledger.json")
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }

	ledger := NewDispatchLedger(DispatchLedgerOptions{
		StatePath:  path,
		LeaseTTL:   5 * time.Minute,
		MaxEntries: 3,
		Now:        clock,
	})

	kExpired := DispatchKey{LaneID: "l", TerminalState: "s", ItemID: "expired", HeadSHA: "1"}
	kCompleted := DispatchKey{LaneID: "l", TerminalState: "s", ItemID: "completed", HeadSHA: "2"}
	kActive := DispatchKey{LaneID: "l", TerminalState: "s", ItemID: "active", HeadSHA: "3"}
	kNewest := DispatchKey{LaneID: "l", TerminalState: "s", ItemID: "newest", HeadSHA: "4"}

	if ok, err := ledger.Claim(kExpired, "a"); err != nil || !ok {
		t.Fatalf("claim expired: %v %v", ok, err)
	}
	now = now.Add(time.Minute)
	if ok, err := ledger.Claim(kCompleted, "a"); err != nil || !ok {
		t.Fatalf("claim completed: %v %v", ok, err)
	}
	if err := ledger.Complete(kCompleted); err != nil {
		t.Fatalf("complete: %v", err)
	}

	// Expire kExpired while keeping kActive leased.
	now = now.Add(5 * time.Minute)
	if ok, err := ledger.Claim(kActive, "a"); err != nil || !ok {
		t.Fatalf("claim active: %v %v", ok, err)
	}

	// Adding kNewest exceeds MaxEntries=3: kExpired (tier 0) must be evicted first.
	now = now.Add(time.Second)
	if ok, err := ledger.Claim(kNewest, "a"); err != nil || !ok {
		t.Fatalf("claim newest: %v %v", ok, err)
	}
	n, err := ledger.Len()
	if err != nil || n != 3 {
		t.Fatalf("Len after eviction = (%d, %v), want (3, nil)", n, err)
	}
	if _, found, _ := ledger.Get(kExpired); found {
		t.Fatalf("expected expired entry to be evicted first")
	}
	if _, found, _ := ledger.Get(kCompleted); !found {
		t.Fatalf("completed entry should survive when an expired entry can be evicted")
	}
	if _, found, _ := ledger.Get(kActive); !found {
		t.Fatalf("active entry should survive when an expired entry can be evicted")
	}

	// Adding one more exceeds capacity with no expired entries left: kCompleted (tier 1) must be evicted before active leases (tier 2).
	kFifth := DispatchKey{LaneID: "l", TerminalState: "s", ItemID: "fifth", HeadSHA: "5"}
	now = now.Add(time.Second)
	if ok, err := ledger.Claim(kFifth, "a"); err != nil || !ok {
		t.Fatalf("claim fifth: %v %v", ok, err)
	}
	if _, found, _ := ledger.Get(kCompleted); found {
		t.Fatalf("expected completed entry to be evicted before active leases")
	}
	if _, found, _ := ledger.Get(kActive); !found {
		t.Fatalf("active entry should survive when a completed entry can be evicted")
	}
	if _, found, _ := ledger.Get(kNewest); !found {
		t.Fatalf("newest active entry should survive")
	}
	if _, found, _ := ledger.Get(kFifth); !found {
		t.Fatalf("protected newly claimed entry must never be evicted")
	}
}

func TestDispatchLedger_FailsClosedOnCorruptOrBadSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "dispatch-ledger.json")
	if err := os.WriteFile(path, []byte("{not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	ledger := NewDispatchLedger(DispatchLedgerOptions{StatePath: path})
	key := DispatchKey{LaneID: "l", TerminalState: "done", ItemID: "1", HeadSHA: "aaa"}
	ok, err := ledger.Claim(key, "orch")
	if ok || err == nil {
		t.Fatalf("corrupt ledger Claim = (%v, %v), want (false, error)", ok, err)
	}

	if err := os.WriteFile(path, []byte(`{"schema_version":99,"entries":{}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ok, err = ledger.Claim(key, "orch")
	if ok || err == nil {
		t.Fatalf("wrong schema Claim = (%v, %v), want (false, error)", ok, err)
	}
}

package mount

import (
	"strconv"
	"testing"
	"time"
)

func TestFallbackLeaseRecordOwnershipAndTimestamp(t *testing.T) {
	now := time.Now()
	ns := now.UnixNano()
	newFields := []string{"123", "inst", "lease-id", strconv.FormatInt(ns, 10)}
	if !fallbackLeaseRecordOwned(newFields, "inst", "lease-id") {
		t.Fatal("new-format matching lease ID not accepted")
	}
	if fallbackLeaseRecordOwned(newFields, "inst", "other-id") {
		t.Fatal("new-format mismatched lease ID accepted")
	}
	if fallbackLeaseRecordOwned(newFields, "other-inst", "lease-id") {
		t.Fatal("new-format mismatched instance token accepted")
	}
	if got, ok := fallbackLeaseRecordTimestamp(newFields); !ok || got != ns {
		t.Fatalf("new-format timestamp = %d, %v; want %d", got, ok, ns)
	}

	oldFields := []string{"123", "inst", strconv.FormatInt(ns, 10)}
	if !fallbackLeaseRecordOwned(oldFields, "inst", "any-new-id") {
		t.Fatal("legacy tokenized record not accepted for same instance")
	}
	if got, ok := fallbackLeaseRecordTimestamp(oldFields); !ok || got != ns {
		t.Fatalf("legacy timestamp = %d, %v; want %d", got, ok, ns)
	}
	if _, ok := fallbackLeaseRecordTimestamp([]string{"123", "inst", "not-a-timestamp"}); ok {
		t.Fatal("invalid timestamp accepted")
	}
	if fallbackLeaseRecordOwned([]string{"123"}, "inst", "id") {
		t.Fatal("untokenized legacy record accepted as owned")
	}
	twoFields := []string{"123", "inst"}
	if !fallbackLeaseRecordOwned(twoFields, "inst", "new-id") {
		t.Fatal("two-field tokenized legacy record not accepted for same instance")
	}
	if fallbackLeaseRecordOwned(twoFields, "other-inst", "new-id") {
		t.Fatal("two-field record accepted for wrong instance")
	}
}

func TestFallbackLeaseAgeClockSkew(t *testing.T) {
	now := time.Now()
	old := now.Add(-10 * time.Minute)
	recent := now.Add(-2 * time.Minute)
	if got := fallbackLeaseAge(now, old, nil); got != 10*time.Minute {
		t.Fatalf("mtime-only age = %s, want 10m", got)
	}
	oldPayload := []string{"123", "inst", "id", strconv.FormatInt(old.UnixNano(), 10)}
	if got := fallbackLeaseAge(now, old, oldPayload); got != 10*time.Minute {
		t.Fatalf("old payload age = %s, want 10m", got)
	}
	newPayload := []string{"123", "inst", "id", strconv.FormatInt(recent.UnixNano(), 10)}
	if got := fallbackLeaseAge(now, old, newPayload); got != 2*time.Minute {
		t.Fatalf("younger payload age = %s, want 2m", got)
	}
	futurePayload := []string{"123", "inst", "id", strconv.FormatInt(now.Add(time.Hour).UnixNano(), 10)}
	if got := fallbackLeaseAge(now, old, futurePayload); got <= 5*time.Minute {
		t.Fatalf("far-future payload age = %s, want bounded above stale age", got)
	}
	if got := fallbackLeaseAge(now, now.Add(time.Hour), nil); got <= 5*time.Minute {
		t.Fatalf("far-future mtime age = %s, want bounded above stale age", got)
	}
	if got := fallbackLeaseAge(now, now.Add(time.Minute), nil); got != 0 {
		t.Fatalf("near-future mtime age = %s, want 0", got)
	}
}

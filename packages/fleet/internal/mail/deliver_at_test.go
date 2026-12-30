package mail

import (
	"encoding/json"
	"testing"
	"time"
)

func TestIsDue_FutureVsPastVsNil(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 15, 0, 0, 0, time.UTC)
	future := now.Add(30 * time.Minute)
	past := now.Add(-1 * time.Second)
	exact := now

	cases := []struct {
		name      string
		deliverAt *time.Time
		want      bool
	}{
		{name: "nil deliver_at is due immediately", deliverAt: nil, want: true},
		{name: "future deliver_at is not due", deliverAt: &future, want: false},
		{name: "exact deliver_at is due", deliverAt: &exact, want: true},
		{name: "past deliver_at is due", deliverAt: &past, want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := Message{
				ID:        "m-test",
				From:      "lin-a",
				To:        "lin-b",
				Body:      "hello",
				DeliverAt: tc.deliverAt,
			}
			if got := IsDue(m, now); got != tc.want {
				t.Fatalf("IsDue(deliverAt=%v, now=%v) = %v, want %v", tc.deliverAt, now, got, tc.want)
			}
		})
	}

	t.Run("json round-trip omits nil and preserves set deliver_at", func(t *testing.T) {
		t.Parallel()
		b, err := json.Marshal(Message{ID: "m-1", From: "a", To: "b", Body: "hi"})
		if err != nil {
			t.Fatalf("marshal nil: %v", err)
		}
		var raw map[string]any
		if err := json.Unmarshal(b, &raw); err != nil {
			t.Fatalf("unmarshal map: %v", err)
		}
		if _, exists := raw["deliver_at"]; exists {
			t.Fatalf("expected deliver_at to be omitted when nil, got %s", string(b))
		}

		b2, err := json.Marshal(Message{ID: "m-2", From: "a", To: "b", Body: "later", DeliverAt: &future})
		if err != nil {
			t.Fatalf("marshal set: %v", err)
		}
		var got Message
		if err := json.Unmarshal(b2, &got); err != nil {
			t.Fatalf("unmarshal set: %v", err)
		}
		if got.DeliverAt == nil || !got.DeliverAt.Equal(future) {
			t.Fatalf("round-tripped DeliverAt=%v, want %v", got.DeliverAt, future)
		}
	})
}

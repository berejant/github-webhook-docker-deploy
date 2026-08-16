package queue

import (
	"context"
	"testing"
	"time"
)

func TestEnqueueDeduplicatesDeliveries(t *testing.T) {
	q := New(8)
	if got := q.Enqueue("d-1", "ghcr.io/o/s", "1.0.0"); got != StatusQueued {
		t.Fatalf("first enqueue = %v", got)
	}
	if got := q.Enqueue("d-1", "ghcr.io/o/s", "1.0.0"); got != StatusDuplicate {
		t.Fatalf("duplicate enqueue = %v, want StatusDuplicate", got)
	}
}

func TestEnqueueFullQueue(t *testing.T) {
	q := New(1)
	if got := q.Enqueue("d-1", "ghcr.io/o/s", "1.0.0"); got != StatusQueued {
		t.Fatalf("first enqueue = %v", got)
	}
	if got := q.Enqueue("d-2", "ghcr.io/o/s", "1.0.1"); got != StatusFull {
		t.Fatalf("second enqueue = %v, want StatusFull", got)
	}
	// A rejected delivery is not marked seen and may be retried later.
	<-q.jobs
	if got := q.Enqueue("d-2", "ghcr.io/o/s", "1.0.1"); got != StatusQueued {
		t.Fatalf("retry enqueue = %v, want StatusQueued", got)
	}
}

func TestOlderQueuedDeliverySuperseded(t *testing.T) {
	q := New(8)
	q.Enqueue("d-1", "ghcr.io/o/s", "1.0.0")
	q.Enqueue("d-2", "ghcr.io/o/s", "1.0.1")
	q.Enqueue("d-3", "ghcr.io/o/other", "2.0.0")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	processed := make(chan Job, 8)
	go q.Run(ctx, func(_ context.Context, job Job) {
		processed <- job
	})

	var got []Job
	timeout := time.After(2 * time.Second)
	for len(got) < 2 {
		select {
		case job := <-processed:
			got = append(got, job)
		case <-timeout:
			t.Fatalf("timed out; processed so far: %+v", got)
		}
	}
	cancel()

	// d-1 must be skipped as superseded; d-2 and d-3 must be processed.
	for _, job := range got {
		if job.DeliveryID == "d-1" {
			t.Fatal("superseded delivery d-1 was processed")
		}
	}
	seen := map[string]bool{}
	for _, job := range got {
		seen[job.DeliveryID] = true
	}
	if !seen["d-2"] || !seen["d-3"] {
		t.Fatalf("expected d-2 and d-3 processed, got %+v", got)
	}
}

package queue

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEnqueueDeduplicatesDeliveries(t *testing.T) {
	q := New(8)
	require.Equal(t, StatusQueued, q.Enqueue("d-1", "ghcr.io/o/s", "1.0.0"))
	require.Equal(t, StatusDuplicate, q.Enqueue("d-1", "ghcr.io/o/s", "1.0.0"))
}

func TestEnqueueFullQueue(t *testing.T) {
	q := New(1)
	require.Equal(t, StatusQueued, q.Enqueue("d-1", "ghcr.io/o/s", "1.0.0"))
	require.Equal(t, StatusFull, q.Enqueue("d-2", "ghcr.io/o/s", "1.0.1"))
	// A rejected delivery is not marked seen and may be retried later.
	<-q.jobs
	require.Equal(t, StatusQueued, q.Enqueue("d-2", "ghcr.io/o/s", "1.0.1"))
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
	deliveries := make([]string, len(got))
	for i, job := range got {
		deliveries[i] = job.DeliveryID
	}
	require.NotContains(t, deliveries, "d-1", "superseded delivery d-1 was processed")
	require.ElementsMatch(t, []string{"d-2", "d-3"}, deliveries)
}

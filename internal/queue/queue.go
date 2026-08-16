// Package queue provides a bounded deployment queue with delivery
// deduplication and per-target coalescing.
package queue

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Job is one accepted package publication awaiting deployment.
type Job struct {
	DeliveryID string
	Repository string // normalized webhook repository, e.g. ghcr.io/org/svc
	Version    string
	Seq        uint64
	ReceivedAt time.Time
}

type Status int

const (
	StatusQueued Status = iota
	StatusDuplicate
	StatusFull
)

const dedupCapacity = 4096

// Queue deduplicates GitHub deliveries by X-GitHub-Delivery, coalesces
// queued work per target repository, and feeds a single worker so that
// deployments are serialized.
type Queue struct {
	mu        sync.Mutex
	seen      map[string]struct{}
	seenOrder []string
	latestSeq map[string]uint64
	nextSeq   uint64
	jobs      chan Job
	nowFn     func() time.Time
}

func New(size int) *Queue {
	return &Queue{
		seen:      make(map[string]struct{}),
		latestSeq: make(map[string]uint64),
		jobs:      make(chan Job, size),
		nowFn:     time.Now,
	}
}

// Enqueue accepts a validated delivery. Repeated delivery IDs are
// deduplicated; a full queue is reported rather than blocking the webhook
// request.
func (q *Queue) Enqueue(deliveryID, repository, version string) Status {
	q.mu.Lock()
	defer q.mu.Unlock()

	if deliveryID != "" {
		if _, dup := q.seen[deliveryID]; dup {
			return StatusDuplicate
		}
	}

	q.nextSeq++
	job := Job{
		DeliveryID: deliveryID,
		Repository: repository,
		Version:    version,
		Seq:        q.nextSeq,
		ReceivedAt: q.nowFn(),
	}

	select {
	case q.jobs <- job:
	default:
		return StatusFull
	}

	// Ordering is by receipt time of the delivery: the newest accepted
	// delivery per repository supersedes older queued ones.
	q.latestSeq[repository] = job.Seq

	if deliveryID != "" {
		q.seen[deliveryID] = struct{}{}
		q.seenOrder = append(q.seenOrder, deliveryID)
		if len(q.seenOrder) > dedupCapacity {
			delete(q.seen, q.seenOrder[0])
			q.seenOrder = q.seenOrder[1:]
		}
	}

	return StatusQueued
}

// Run consumes jobs until ctx is cancelled, invoking process for each job
// that has not been superseded by a newer delivery for the same target.
func (q *Queue) Run(ctx context.Context, process func(context.Context, Job)) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-q.jobs:
			if q.superseded(job) {
				slog.Info(
					"queued deployment superseded by a newer delivery for the same target; skipping deployment",
					"reason", "superseded_by_newer_delivery",
					"delivery_id", job.DeliveryID,
					"webhook_repository", job.Repository,
					"version", job.Version,
				)
				continue
			}
			process(ctx, job)
		}
	}
}

func (q *Queue) superseded(job Job) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.latestSeq[job.Repository] > job.Seq
}

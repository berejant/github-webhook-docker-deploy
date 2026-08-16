package webhook

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"

	"github-webhook-docker-deploy/internal/config"
	"github-webhook-docker-deploy/internal/queue"
)

// Enqueuer accepts validated publications for asynchronous deployment.
type Enqueuer interface {
	Enqueue(deliveryID, repository, version string) queue.Status
}

// Handler serves the single webhook endpoint for all supported GitHub
// projects.
type Handler struct {
	cfg   config.Config
	queue Enqueuer
}

func NewHandler(cfg config.Config, q Enqueuer) *Handler {
	return &Handler{cfg: cfg, queue: q}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, h.cfg.MaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "request body too large or unreadable", http.StatusRequestEntityTooLarge)
		return
	}

	delivery := r.Header.Get("X-GitHub-Delivery")
	event := r.Header.Get("X-GitHub-Event")

	// Verify the signature before trusting anything in the payload,
	// regardless of event type.
	if !VerifySignature(body, r.Header.Get("X-Hub-Signature-256"), h.cfg.Secrets) {
		slog.Info("webhook signature verification failed",
			"delivery_id", delivery,
			"event", event,
		)
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	switch event {
	case "ping":
		// Ping is answered promptly: no Docker inspection, no package
		// parsing, no queued deployment work.
		slog.Info("received GitHub ping", "delivery_id", delivery)
		respondJSON(w, http.StatusOK, map[string]any{
			"ok":    true,
			"event": "ping",
		})

	case "package", "registry_package":
		h.handlePackage(w, delivery, body)

	default:
		slog.Info("ignoring unsupported webhook event",
			"delivery_id", delivery,
			"event", event,
		)
		respondJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"ignored": true,
		})
	}
}

func (h *Handler) handlePackage(w http.ResponseWriter, delivery string, body []byte) {
	pub, reject := ParsePackageEvent(
		body,
		h.cfg.AllowedOwners,
		h.cfg.AllowedRegistries,
		h.cfg.AllowLatestTag,
	)
	if reject != nil {
		if reject.Reason == "invalid_version" {
			slog.Info("package webhook tag failed validation; skipping deployment",
				"delivery_id", delivery,
				"reason", "invalid_version",
				"detail", reject.Detail,
			)
		} else {
			slog.Info("ignoring package webhook",
				"delivery_id", delivery,
				"detail", reject.Detail,
			)
		}
		respondJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"skipped": reject.Reason,
		})
		return
	}

	switch h.queue.Enqueue(delivery, pub.Repository, pub.Version) {
	case queue.StatusDuplicate:
		slog.Info("duplicate webhook delivery deduplicated",
			"delivery_id", delivery,
			"webhook_repository", pub.Repository,
			"version", pub.Version,
		)
		respondJSON(w, http.StatusAccepted, map[string]any{
			"ok":        true,
			"duplicate": true,
		})

	case queue.StatusFull:
		slog.Warn("deployment queue is full; rejecting delivery",
			"delivery_id", delivery,
			"webhook_repository", pub.Repository,
		)
		http.Error(w, "deployment queue is full", http.StatusServiceUnavailable)

	default:
		slog.Info("queued deployment",
			"delivery_id", delivery,
			"webhook_repository", pub.Repository,
			"version", pub.Version,
		)
		respondJSON(w, http.StatusAccepted, map[string]any{
			"ok":     true,
			"queued": true,
		})
	}
}

func respondJSON(w http.ResponseWriter, status int, payload map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

package webhook

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github-webhook-docker-deploy/internal/config"
	"github-webhook-docker-deploy/internal/queue"
)

type fakeQueue struct {
	status  queue.Status
	entries []struct{ delivery, repo, version string }
}

func (f *fakeQueue) Enqueue(deliveryID, repository, version string) queue.Status {
	f.entries = append(f.entries, struct{ delivery, repo, version string }{deliveryID, repository, version})
	return f.status
}

func testConfig() config.Config {
	return config.Config{
		HTTPAddr:           ":8080",
		Secrets:            []string{"secret-1", "secret-2"},
		AllowedOwners:      []string{"example-org"},
		AllowedRegistries:  []string{"ghcr.io"},
		AllowedProjectRoot: "/opt",
		MaxBodyBytes:       1 << 20,
	}
}

func newTestHandler(t *testing.T, q Enqueuer) *Handler {
	t.Helper()
	return NewHandler(testConfig(), q)
}

func doRequest(t *testing.T, h *Handler, event, delivery string, body []byte, secret string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook", bytes.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		req.Header.Set("X-Hub-Signature-256", sign(body, secret))
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPingReturns200AndDoesNotTouchQueue(t *testing.T) {
	q := &fakeQueue{}
	h := newTestHandler(t, q)

	rec := doRequest(t, h, "ping", "d-1", []byte(`{"zen":"keep it simple"}`), "secret-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ping"`) {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if len(q.entries) != 0 {
		t.Fatal("ping must not queue deployment work")
	}
}

func TestInvalidSignatureReturns401(t *testing.T) {
	q := &fakeQueue{}
	h := newTestHandler(t, q)

	rec := doRequest(t, h, "ping", "d-1", []byte(`{}`), "wrong-secret")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}

	rec = doRequest(t, h, "package", "d-2", packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0"), "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("missing signature status = %d, want 401", rec.Code)
	}
	if len(q.entries) != 0 {
		t.Fatal("unverified request must not queue work")
	}
}

func TestSignatureValidUnderAnyConfiguredSecret(t *testing.T) {
	q := &fakeQueue{status: queue.StatusQueued}
	h := newTestHandler(t, q)
	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")

	for _, secret := range []string{"secret-1", "secret-2"} {
		rec := doRequest(t, h, "package", "d-"+secret, body, secret)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("secret %s: status = %d, want 202", secret, rec.Code)
		}
	}
	if len(q.entries) != 2 {
		t.Fatalf("queue entries = %d, want 2", len(q.entries))
	}
}

func TestSignatureValidUnderNoConfiguredSecret(t *testing.T) {
	q := &fakeQueue{}
	h := newTestHandler(t, q)
	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")

	rec := doRequest(t, h, "package", "d-1", body, "some-other-secret")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
	if len(q.entries) != 0 {
		t.Fatal("unverified request must not queue work")
	}
}

func TestValidPackagePublicationQueued(t *testing.T) {
	q := &fakeQueue{status: queue.StatusQueued}
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "my-service", "https://ghcr.io", "1.2.3")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	if len(q.entries) != 1 {
		t.Fatalf("queue entries = %d, want 1", len(q.entries))
	}
	e := q.entries[0]
	if e.repo != "ghcr.io/example-org/my-service" || e.version != "1.2.3" || e.delivery != "d-1" {
		t.Fatalf("queued entry = %+v", e)
	}
}

func TestRegistryPackageEventQueued(t *testing.T) {
	q := &fakeQueue{status: queue.StatusQueued}
	h := newTestHandler(t, q)

	body := []byte(`{
		"action": "published",
		"registry_package": {
			"name": "my-service",
			"namespace": "example-org",
			"ecosystem": "CONTAINER",
			"package_version": {
				"package_url": "ghcr.io/example-org/my-service:1.2.3",
				"container_metadata": {"tag": {"name": "1.2.3"}}
			}
		}
	}`)
	rec := doRequest(t, h, "registry_package", "d-1", body, "secret-1")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202: %s", rec.Code, rec.Body.String())
	}
	if len(q.entries) != 1 {
		t.Fatalf("queue entries = %d, want 1", len(q.entries))
	}
}

func TestNonAllowlistedOwnerIgnored(t *testing.T) {
	q := &fakeQueue{}
	h := newTestHandler(t, q)

	body := packageBody("published", "evil-org", "svc", "https://ghcr.io", "1.0.0")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if len(q.entries) != 0 {
		t.Fatal("non-allowlisted owner must not queue work")
	}
}

func TestInvalidTagSkipped(t *testing.T) {
	q := &fakeQueue{}
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "latest")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "invalid_version") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if len(q.entries) != 0 {
		t.Fatal("invalid tag must not queue work")
	}
}

func TestDuplicateDeliveryResponse(t *testing.T) {
	q := &fakeQueue{status: queue.StatusDuplicate}
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "duplicate") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

func TestQueueFullReturns503(t *testing.T) {
	q := &fakeQueue{status: queue.StatusFull}
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", rec.Code)
	}
}

func TestUnsupportedEventIgnored(t *testing.T) {
	q := &fakeQueue{}
	h := newTestHandler(t, q)

	rec := doRequest(t, h, "push", "d-1", []byte(`{}`), "secret-1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "ignored") {
		t.Fatalf("body = %s", rec.Body.String())
	}
	if len(q.entries) != 0 {
		t.Fatal("unsupported event must not queue work")
	}

	// Signature verification comes first even for unsupported events.
	rec = doRequest(t, h, "push", "d-2", []byte(`{}`), "wrong-secret")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unsupported event with bad signature: status = %d, want 401", rec.Code)
	}
}

func TestNonPostMethodRejected(t *testing.T) {
	h := newTestHandler(t, &fakeQueue{})
	req := httptest.NewRequest(http.MethodGet, "/webhook", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

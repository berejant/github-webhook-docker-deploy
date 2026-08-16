package webhook

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github-webhook-docker-deploy/internal/config"
	"github-webhook-docker-deploy/internal/queue"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type mockQueue struct {
	mock.Mock
}

func (m *mockQueue) Enqueue(deliveryID, repository, version string) queue.Status {
	return m.Called(deliveryID, repository, version).Get(0).(queue.Status)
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
	q := &mockQueue{}
	h := newTestHandler(t, q)

	rec := doRequest(t, h, "ping", "d-1", []byte(`{"zen":"keep it simple"}`), "secret-1")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"ping"`)
	q.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything)
}

func TestInvalidSignatureReturns401(t *testing.T) {
	q := &mockQueue{}
	h := newTestHandler(t, q)

	rec := doRequest(t, h, "ping", "d-1", []byte(`{}`), "wrong-secret")
	require.Equal(t, http.StatusUnauthorized, rec.Code)

	rec = doRequest(t, h, "package", "d-2", packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0"), "")
	require.Equal(t, http.StatusUnauthorized, rec.Code, "missing signature must be rejected")
	q.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything)
}

func TestSignatureValidUnderAnyConfiguredSecret(t *testing.T) {
	q := &mockQueue{}
	q.On("Enqueue", mock.Anything, mock.Anything, mock.Anything).Return(queue.StatusQueued)
	h := newTestHandler(t, q)
	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")

	for _, secret := range []string{"secret-1", "secret-2"} {
		rec := doRequest(t, h, "package", "d-"+secret, body, secret)
		require.Equal(t, http.StatusAccepted, rec.Code, "secret %s", secret)
	}
	q.AssertNumberOfCalls(t, "Enqueue", 2)
}

func TestSignatureValidUnderNoConfiguredSecret(t *testing.T) {
	q := &mockQueue{}
	h := newTestHandler(t, q)
	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")

	rec := doRequest(t, h, "package", "d-1", body, "some-other-secret")
	require.Equal(t, http.StatusUnauthorized, rec.Code)
	q.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything)
}

func TestValidPackagePublicationQueued(t *testing.T) {
	q := &mockQueue{}
	q.On("Enqueue", "d-1", "ghcr.io/example-org/my-service", "1.2.3").Return(queue.StatusQueued).Once()
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "my-service", "https://ghcr.io", "1.2.3")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	q.AssertExpectations(t)
}

func TestRegistryPackageEventQueued(t *testing.T) {
	q := &mockQueue{}
	q.On("Enqueue", "d-1", "ghcr.io/example-org/my-service", "1.2.3").Return(queue.StatusQueued).Once()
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
	require.Equal(t, http.StatusAccepted, rec.Code, "body: %s", rec.Body.String())
	q.AssertExpectations(t)
}

func TestNonAllowlistedOwnerIgnored(t *testing.T) {
	q := &mockQueue{}
	h := newTestHandler(t, q)

	body := packageBody("published", "evil-org", "svc", "https://ghcr.io", "1.0.0")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	require.Equal(t, http.StatusOK, rec.Code)
	q.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything)
}

func TestInvalidTagSkipped(t *testing.T) {
	q := &mockQueue{}
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "latest")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "invalid_version")
	q.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything)
}

func TestDuplicateDeliveryResponse(t *testing.T) {
	q := &mockQueue{}
	q.On("Enqueue", mock.Anything, mock.Anything, mock.Anything).Return(queue.StatusDuplicate)
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	require.Equal(t, http.StatusAccepted, rec.Code)
	assert.Contains(t, rec.Body.String(), "duplicate")
}

func TestQueueFullReturns503(t *testing.T) {
	q := &mockQueue{}
	q.On("Enqueue", mock.Anything, mock.Anything, mock.Anything).Return(queue.StatusFull)
	h := newTestHandler(t, q)

	body := packageBody("published", "example-org", "svc", "https://ghcr.io", "1.0.0")
	rec := doRequest(t, h, "package", "d-1", body, "secret-1")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

func TestUnsupportedEventIgnored(t *testing.T) {
	q := &mockQueue{}
	h := newTestHandler(t, q)

	rec := doRequest(t, h, "push", "d-1", []byte(`{}`), "secret-1")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "ignored")
	q.AssertNotCalled(t, "Enqueue", mock.Anything, mock.Anything, mock.Anything)

	// Signature verification comes first even for unsupported events.
	rec = doRequest(t, h, "push", "d-2", []byte(`{}`), "wrong-secret")
	require.Equal(t, http.StatusUnauthorized, rec.Code, "unsupported event with bad signature")
}

func TestNonPostMethodRejected(t *testing.T) {
	h := newTestHandler(t, &mockQueue{})
	req := httptest.NewRequest(http.MethodGet, "/webhook", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	require.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

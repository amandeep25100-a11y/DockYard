package docker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// roundTripFunc lets a test answer like an engine without a socket.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func response(code int, body string) *http.Response {
	return &http.Response{
		StatusCode: code,
		Body:       io.NopCloser(strings.NewReader(body)),
		Header:     http.Header{"Content-Type": []string{"application/json"}},
	}
}

func testClient(rt http.RoundTripper) *Client {
	return &Client{
		http:  &http.Client{Transport: rt},
		base:  "http://docker",
		Retry: RetryPolicy{Attempts: 3, Base: time.Millisecond, Max: 5 * time.Millisecond},
	}
}

// A read that fails while the engine is away is retried and then succeeds, so a
// brief daemon restart does not become a false "everything disappeared" pass.
func TestReadRetriesUntilTheEngineAnswers(t *testing.T) {
	attempts := 0
	c := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		if attempts < 3 {
			return nil, errors.New("dial unix /var/run/docker.sock: connect: connection refused")
		}
		return response(http.StatusOK, `[]`), nil
	}))
	var out []ContainerSummary
	if err := c.do(context.Background(), http.MethodGet, "/containers/json", nil, &out); err != nil {
		t.Fatalf("read after recovery failed: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

// A write is never retried automatically: the caller must find out whether the
// change happened before repeating a non-idempotent operation.
func TestWriteIsNotRetried(t *testing.T) {
	attempts := 0
	c := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		return nil, errors.New("connection reset by peer")
	}))
	err := c.do(context.Background(), http.MethodPost, "/containers/create", map[string]any{}, nil)
	if err == nil {
		t.Fatal("a failed write reported success")
	}
	if attempts != 1 {
		t.Fatalf("a write was attempted %d times", attempts)
	}
	if !IsUnavailable(err) {
		t.Fatal("a transport failure was not classified as an unavailable engine")
	}
}

// The retry is bounded: a permanently absent engine returns an error and is not
// mistaken for an empty result, which would let reconciliation resolve drifts.
func TestUnavailableEngineIsNeverAnEmptyResult(t *testing.T) {
	attempts := 0
	c := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		return nil, errors.New("connect: no such file or directory")
	}))
	var out []ContainerSummary
	err := c.do(context.Background(), http.MethodGet, "/containers/json", nil, &out)
	if err == nil {
		t.Fatal("an unreachable engine produced a successful empty read")
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want the bounded 3", attempts)
	}
	if !IsUnavailable(err) {
		t.Fatal("the error was not classified as an unavailable engine")
	}
}

// A 404 is an answer about the resource, not an outage: it must not be retried
// and must stay distinguishable from unavailability.
func TestNotFoundIsNotAnOutage(t *testing.T) {
	attempts := 0
	c := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		return response(http.StatusNotFound, `{"message":"no such container"}`), nil
	}))
	_, err := c.InspectContainer(context.Background(), "abc")
	if err == nil {
		t.Fatal("a missing container returned no error")
	}
	if attempts != 1 {
		t.Fatalf("a 404 was attempted %d times", attempts)
	}
	if !IsNotFound(err) {
		t.Fatal("a 404 was not reported as not found")
	}
	if IsUnavailable(err) {
		t.Fatal("a 404 was classified as an outage")
	}
}

// A 5xx means the engine answered but cannot serve the request; a read is
// retried, and the failure is still reported after the bound.
func TestServerErrorIsRetriedThenReported(t *testing.T) {
	attempts := 0
	c := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		return response(http.StatusBadGateway, `{"message":"starting"}`), nil
	}))
	_, err := c.ListVolumes(context.Background(), nil)
	if err == nil {
		t.Fatal("a failing engine returned success")
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
	if !IsUnavailable(err) {
		t.Fatal("a 5xx was not classified as unavailability")
	}
}

// A cancelled context stops the retry loop instead of sleeping through it.
func TestRetryStopsWhenTheContextEnds(t *testing.T) {
	attempts := 0
	c := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		attempts++
		return nil, errors.New("connection refused")
	}))
	c.Retry = RetryPolicy{Attempts: 50, Base: 50 * time.Millisecond, Max: time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := c.Ping(ctx)
	if err == nil {
		t.Fatal("a cancelled retry reported success")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("the retry loop ignored the context deadline (%s)", time.Since(start))
	}
	if attempts > 5 {
		t.Fatalf("attempts = %d; the context did not stop the loop", attempts)
	}
}

// The negotiated version is still read from a normal answer, so the retry loop
// did not break the request path.
func TestNegotiateStillDecodesTheVersion(t *testing.T) {
	c := testClient(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/version" {
			return response(http.StatusNotFound, `{}`), nil
		}
		raw, _ := json.Marshal(map[string]string{"ApiVersion": "1.45", "Version": "27.0"})
		return response(http.StatusOK, string(raw)), nil
	}))
	if err := c.Negotiate(context.Background()); err != nil {
		t.Fatalf("negotiate: %v", err)
	}
	if c.Version() != "1.45" {
		t.Fatalf("api version = %q", c.Version())
	}
}

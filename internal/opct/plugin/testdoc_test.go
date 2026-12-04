package plugin

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestDocForTest(t *testing.T, url string, sleepCalls *int) *TestDocumentation {
	t.Helper()
	doc := NewTestDocumentation("https://example.com/blob/doc.md", url)
	// Disable real sleep, count calls
	doc.SetSleepFunc(func(d time.Duration) {
		if sleepCalls != nil {
			*sleepCalls++
		}
	})
	return doc
}

func TestLoad_RetrySucceedsOnSecondAttempt(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("## [sig-foo] test\n- Defined in code as: [sig-foo] test\n"))
	}))
	defer srv.Close()

	sleepCalls := 0
	doc := newTestDocForTest(t, srv.URL, &sleepCalls)
	// Use server's client to avoid proxy issues
	doc.SetHTTPClient(srv.Client())

	err := doc.Load()
	require.NoError(t, err)
	assert.Equal(t, 2, attempts, "should have retried once on 500 then succeeded")
	assert.Equal(t, 1, sleepCalls, "should have slept once between attempts")
	require.NotNil(t, doc.Raw)
	assert.Contains(t, *doc.Raw, "sig-foo")
}

func TestLoad_ExhaustionWithRetryable500(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	sleepCalls := 0
	doc := newTestDocForTest(t, srv.URL, &sleepCalls)
	doc.SetHTTPClient(srv.Client())

	err := doc.Load()
	require.Error(t, err)
	assert.Equal(t, 3, attempts, "should exhaust 3 attempts on retryable 500")
	assert.Equal(t, 2, sleepCalls, "should sleep twice for 3 attempts")
	assert.Contains(t, err.Error(), "500")
	assert.Contains(t, err.Error(), srv.URL)
	assert.Contains(t, err.Error(), "after 3 attempts")
}

func TestLoad_NonRetryable404NoRetry(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	sleepCalls := 0
	doc := newTestDocForTest(t, srv.URL, &sleepCalls)
	doc.SetHTTPClient(srv.Client())

	err := doc.Load()
	require.Error(t, err)
	assert.Equal(t, 1, attempts, "404 must not be retried")
	assert.Equal(t, 0, sleepCalls)
	assert.Contains(t, err.Error(), "404")
	assert.Contains(t, err.Error(), srv.URL)
}

func TestLoad_NonRetryableOther4xxNoRetry(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusForbidden, http.StatusUnauthorized} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			attempts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				w.WriteHeader(code)
			}))
			defer srv.Close()

			sleepCalls := 0
			doc := newTestDocForTest(t, srv.URL, &sleepCalls)
			doc.SetHTTPClient(srv.Client())

			err := doc.Load()
			require.Error(t, err)
			assert.Equal(t, 1, attempts)
			assert.Equal(t, 0, sleepCalls)
		})
	}
}

func TestLoad_Retryable408And429(t *testing.T) {
	for _, code := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			attempts := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				w.WriteHeader(code)
			}))
			defer srv.Close()

			sleepCalls := 0
			doc := newTestDocForTest(t, srv.URL, &sleepCalls)
			doc.SetHTTPClient(srv.Client())

			err := doc.Load()
			require.Error(t, err)
			assert.Equal(t, 3, attempts, "408/429 should be retried")
			assert.Equal(t, 2, sleepCalls)
		})
	}
}

func TestLoad_NetworkErrorRetry(t *testing.T) {
	// Use a server that closes immediately to simulate network error? Instead use invalid client.
	// Simpler: use a transport that fails.
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		// Simulate network error by hijacking? Easiest: close connection
		hj, ok := w.(http.Hijacker)
		if ok {
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sleepCalls := 0
	doc := newTestDocForTest(t, srv.URL, &sleepCalls)
	doc.SetHTTPClient(srv.Client())

	err := doc.Load()
	// Should retry 3 times on network error
	require.Error(t, err)
	assert.Equal(t, 3, attempts)
	assert.Equal(t, 2, sleepCalls)
}

func TestLoad_SuccessNoRetry(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	sleepCalls := 0
	doc := newTestDocForTest(t, srv.URL, &sleepCalls)
	doc.SetHTTPClient(srv.Client())

	err := doc.Load()
	require.NoError(t, err)
	assert.Equal(t, 1, attempts)
	assert.Equal(t, 0, sleepCalls)
}

func TestLoad_ErrorIncludesURLAndStatus(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	doc := newTestDocForTest(t, srv.URL, nil)
	doc.SetHTTPClient(srv.Client())

	err := doc.Load()
	require.Error(t, err)
	assert.Contains(t, err.Error(), srv.URL)
	assert.Contains(t, err.Error(), "500")
}

func TestLoad_TimeoutThenSuccess(t *testing.T) {
	// First attempt times out (client timeout), second succeeds — verifies per-attempt timeout is retried.
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			// Simulate slow handler exceeding client timeout
			time.Sleep(50 * time.Millisecond)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	sleepCalls := 0
	doc := newTestDocForTest(t, srv.URL, &sleepCalls)
	// Very short timeout to trigger DeadlineExceeded on first attempt
	client := srv.Client()
	client.Timeout = 10 * time.Millisecond
	doc.SetHTTPClient(client)

	err := doc.Load()
	require.NoError(t, err)
	assert.Equal(t, 2, attempts, "timeout should be retried and succeed on second attempt")
	assert.Equal(t, 1, sleepCalls)
}

func TestLoad_BuildIndexBoundsCheck(t *testing.T) {
	// Malformed doc with no preceding header — should not panic
	doc := NewTestDocumentation("https://example.com/blob/doc.md", "https://example.com/raw.md")
	malformed := "- Defined in code as: [sig-foo] test\n"
	doc.Raw = &malformed
	require.NotPanics(t, func() {
		require.NoError(t, doc.BuildIndex())
	})
}

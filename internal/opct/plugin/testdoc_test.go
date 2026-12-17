package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/hashicorp/go-retryablehttp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestRetryClient(t *testing.T, httpClient *http.Client) *retryablehttp.Client {
	t.Helper()
	c := newDocRetryClient()
	c.HTTPClient = httpClient
	c.RetryWaitMin = 0
	c.RetryWaitMax = 0
	return c
}

func TestLoad(t *testing.T) {
	tests := []struct {
		name         string
		newHandler   func(attempts *int) http.HandlerFunc
		modifyClient func(c *retryablehttp.Client)
		wantErr      bool
		wantAttempts int
		errContains  []string
		rawContains  string
	}{
		{
			name: "success on first attempt",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("ok"))
				}
			},
			wantAttempts: 1,
		},
		{
			name: "retry succeeds on second attempt",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					if *attempts == 1 {
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("## [sig-foo] test\n- Defined in code as: [sig-foo] test\n"))
				}
			},
			wantAttempts: 2,
			rawContains:  "sig-foo",
		},
		{
			name: "exhaustion with retryable 500",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusInternalServerError)
				}
			},
			wantErr:      true,
			wantAttempts: 3,
			errContains:  []string{"500"},
		},
		{
			name: "404 is not retried",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusNotFound)
				}
			},
			wantErr:      true,
			wantAttempts: 1,
			errContains:  []string{"404"},
		},
		{
			name: "400 is not retried",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusBadRequest)
				}
			},
			wantErr:      true,
			wantAttempts: 1,
		},
		{
			name: "403 is not retried",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusForbidden)
				}
			},
			wantErr:      true,
			wantAttempts: 1,
		},
		{
			name: "401 is not retried",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusUnauthorized)
				}
			},
			wantErr:      true,
			wantAttempts: 1,
		},
		{
			name: "408 is retried",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusRequestTimeout)
				}
			},
			wantErr:      true,
			wantAttempts: 3,
			errContains:  []string{"408"},
		},
		{
			name: "429 is retried",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					w.WriteHeader(http.StatusTooManyRequests)
				}
			},
			wantErr:      true,
			wantAttempts: 3,
			errContains:  []string{"429"},
		},
		{
			name: "network error is retried",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					hj, ok := w.(http.Hijacker)
					if ok {
						conn, _, _ := hj.Hijack()
						_ = conn.Close()
						return
					}
					w.WriteHeader(http.StatusOK)
				}
			},
			wantErr:      true,
			wantAttempts: 3,
		},
		{
			name: "timeout then success",
			newHandler: func(attempts *int) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					*attempts++
					if *attempts == 1 {
						time.Sleep(1 * time.Second)
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("ok"))
				}
			},
			modifyClient: func(c *retryablehttp.Client) {
				c.HTTPClient.Timeout = 200 * time.Millisecond
			},
			wantAttempts: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var attempts int
			srv := httptest.NewServer(tt.newHandler(&attempts))
			defer srv.Close()

			doc := NewTestDocumentation("https://example.com/blob/doc.md", srv.URL)
			rc := newTestRetryClient(t, srv.Client())
			if tt.modifyClient != nil {
				tt.modifyClient(rc)
			}
			doc.SetRetryClient(rc)

			err := doc.Load(context.Background())
			if tt.wantErr {
				require.Error(t, err)
				for _, s := range tt.errContains {
					assert.Contains(t, err.Error(), s)
				}
				assert.Contains(t, err.Error(), srv.URL)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantAttempts, attempts)
			if tt.rawContains != "" {
				require.NotNil(t, doc.Raw)
				assert.Contains(t, *doc.Raw, tt.rawContains)
			}
		})
	}
}

func TestBuildIndex_BoundsCheck(t *testing.T) {
	doc := NewTestDocumentation("https://example.com/blob/doc.md", "https://example.com/raw.md")
	malformed := "- Defined in code as: [sig-foo] test\n"
	doc.Raw = &malformed
	require.NotPanics(t, func() {
		require.NoError(t, doc.BuildIndex())
	})
}

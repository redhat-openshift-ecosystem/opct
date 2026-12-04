package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"
)

// TestDocumentation is the struct that holds the test documentation.
// The struct is used to store the documentation URL, the raw data, and the
// tests indexed by name.
// The test documentation is discovered by name, and the URL fragment is used
// to mount the URL for the test documentation.
type TestDocumentation struct {
	// UserBaseURL is a the User Facing base URL for the documentation.
	UserBaseURL *string

	// SourceBaseURL is the raw URL to be indexed.
	SourceBaseURL *string

	// Raw stores the data extracted from SourceBaseURL.
	Raw *string

	// Tests is the map indexed by test name, with URL fragment (page references) as a value.
	// Example: for the e2e test '[sig-machinery] run instance', the following map will be created:
	// map['[sig-machinery] run instance']='#sig-machinery--run-instance'
	Tests map[string]*TestDocumentationItem

	// httpClient is the HTTP client used for requests. If nil, a default
	// client with timeout is used. Exported for testing injection via setters.
	httpClient *http.Client
	sleep      func(time.Duration)
}

// TestDocumentationItem refers to items documented by
type TestDocumentationItem struct {
	Title string
	Name  string
	// URLFragment stores the discovered fragment parsed by the Documentation page,
	// indexed by test name, used to mount the Documentation URL for failed tests.
	URLFragment string
}

const (
	docDefaultTimeout = 10 * time.Second
	docMaxAttempts    = 3
)

var docBackoffs = []time.Duration{1 * time.Second, 2 * time.Second}

var docDefaultClient = &http.Client{Timeout: docDefaultTimeout}

func NewTestDocumentation(user, source string) *TestDocumentation {
	return &TestDocumentation{
		UserBaseURL:   &user,
		SourceBaseURL: &source,
		httpClient:    docDefaultClient,
		sleep:         time.Sleep,
	}
}

// SetHTTPClient overrides the HTTP client (for tests).
func (d *TestDocumentation) SetHTTPClient(c *http.Client) {
	d.httpClient = c
}

// SetSleepFunc overrides the sleep func (for tests to avoid real waits).
func (d *TestDocumentation) SetSleepFunc(fn func(time.Duration)) {
	d.sleep = fn
}

// isRetryableStatus returns true for transient HTTP statuses that may
// succeed on retry. Do not retry 404 or other 4xx outside allowlist.
func isRetryableStatus(code int) bool {
	if code == 408 || code == 429 {
		return true
	}
	if code >= 500 && code <= 599 {
		return true
	}
	return false
}

func backoffForAttempt(attempt int) time.Duration {
	// attempt is 1-indexed: 1 -> backoffs[0], 2 -> backoffs[1]
	idx := attempt - 1
	if idx < 0 {
		return 0
	}
	if idx < len(docBackoffs) {
		return docBackoffs[idx]
	}
	return docBackoffs[len(docBackoffs)-1]
}

// Load documentation from Suite and save it to further query
func (d *TestDocumentation) Load() error {
	app := "Test Documentation"
	url := ""
	if d.SourceBaseURL != nil {
		url = *d.SourceBaseURL
	}

	client := d.httpClient
	if client == nil {
		client = docDefaultClient
	}
	sleepFn := d.sleep
	if sleepFn == nil {
		sleepFn = time.Sleep
	}

	var lastErr error
	var lastStatus int
	var statusSeen bool

	for attempt := 1; attempt <= docMaxAttempts; attempt++ {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
		if err != nil {
			// Invalid request — never retry.
			return fmt.Errorf("failed to create request to get %s %q: %w", app, url, err)
		}

		res, err := client.Do(req)
		if err != nil {
			// Do not retry parent context cancellation, but retry per-attempt timeouts
			// (client Timeout surfaces as DeadlineExceeded with Background context).
			if errors.Is(err, context.Canceled) {
				return fmt.Errorf("request to %s %q failed: %w", app, url, err)
			}
			if errors.Is(err, context.DeadlineExceeded) && req.Context().Err() != nil {
				return fmt.Errorf("request to %s %q failed: %w", app, url, err)
			}
			lastErr = err
			log.Debugf("attempt %d/%d: request to %s %q failed: %v", attempt, docMaxAttempts, app, url, err)
			if attempt < docMaxAttempts {
				sleepFn(backoffForAttempt(attempt))
				continue
			}
			return fmt.Errorf("failed to make request to %s %q after %d attempts: %w", app, url, docMaxAttempts, lastErr)
		}

		if res.StatusCode == http.StatusOK {
			resBody, err := io.ReadAll(res.Body)
			closeErr := res.Body.Close()
			if closeErr != nil {
				log.Warnf("failed to close response body from %s %q: %v", app, url, closeErr)
			}
			if err != nil {
				// Treat body-read errors as retryable transient.
				log.Debugf("attempt %d/%d: failed to read response body for %s %q (status %d): %v", attempt, docMaxAttempts, app, url, res.StatusCode, err)
				if attempt < docMaxAttempts {
					sleepFn(backoffForAttempt(attempt))
					continue
				}
				return fmt.Errorf("failed to read response body for %s %q (status %d) after %d attempts: %w", app, url, res.StatusCode, docMaxAttempts, err)
			}
			str := string(resBody)
			d.Raw = &str
			return nil
		}

		// Non-200: drain and close before retry decision.
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()

		lastStatus = res.StatusCode
		statusSeen = true

		if !isRetryableStatus(res.StatusCode) {
			return fmt.Errorf("unexpected HTTP status code %d to %s %q", res.StatusCode, app, url)
		}

		log.Debugf("attempt %d/%d: unexpected HTTP status code %d to %s %q, retrying", attempt, docMaxAttempts, res.StatusCode, app, url)
		lastErr = fmt.Errorf("unexpected HTTP status code %d to %s %q", res.StatusCode, app, url)
		if attempt < docMaxAttempts {
			sleepFn(backoffForAttempt(attempt))
			continue
		}

		// Exhausted retries on retryable status.
		if statusSeen {
			return fmt.Errorf("unexpected HTTP status code %d to %s %q after %d attempts", lastStatus, app, url, docMaxAttempts)
		}
		return fmt.Errorf("unexpected HTTP status code to %s %q after %d attempts: %w", app, url, docMaxAttempts, lastErr)
	}

	return fmt.Errorf("unexpected error loading %s %q", app, url)
}

// BuildIndex reads the raw Document, discoverying the test name, and the URL
// fragments. The parser is based in the Kubernetes Conformance documentation:
// https://github.com/cncf/k8s-conformance/blob/master/docs/KubeConformance-1.27.md
func (d *TestDocumentation) BuildIndex() error {
	lines := strings.Split(*d.Raw, "\n")
	d.Tests = make(map[string]*TestDocumentationItem, len(lines))
	for number, line := range lines {

		// Build index for Kubernetes Conformance tests, parsing the page for version:
		// https://github.com/cncf/k8s-conformance/blob/master/docs/KubeConformance-1.27.md
		if strings.HasPrefix(line, "- Defined in code as: ") {
			testArr := strings.Split(line, "Defined in code as: ")
			if len(testArr) < 2 {
				log.Debugf("Error BuildIndex(): unable to build documentation index for line: %s", line)
			}
			testName := testArr[1]
			if number < 3 {
				log.Debugf("BuildIndex(): skipping malformed documentation line %d: %s", number, line)
				continue
			}
			d.Tests[testName] = &TestDocumentationItem{
				Name: testName,
				// The test reference/section are defined in the third line before the name definition.
				Title: lines[number-3],
			}

			// create url fragment for each test section
			reDoc := regexp.MustCompile(`^## \[(.*)\]`)
			match := reDoc.FindStringSubmatch(lines[number-3])
			if len(match) == 2 {
				fragment := match[1]
				// mount the fragment removing undesired symbols.
				for _, c := range []string{":", "-", ".", ",", "="} {
					fragment = strings.ReplaceAll(fragment, c, "")
				}
				fragment = strings.ReplaceAll(fragment, " ", "-")
				fragment = strings.ToLower(fragment)
				d.Tests[testName].URLFragment = fmt.Sprintf("%s#%s", *d.UserBaseURL, fragment)
			}
		}
	}
	return nil
}

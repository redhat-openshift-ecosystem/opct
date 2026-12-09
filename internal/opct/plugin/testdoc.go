package plugin

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/hashicorp/go-retryablehttp"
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

	retryClient *retryablehttp.Client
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
	docMaxRetries     = 2 // 2 retries = 3 total attempts
)

func newDocRetryClient() *retryablehttp.Client {
	c := retryablehttp.NewClient()
	c.RetryMax = docMaxRetries
	c.RetryWaitMin = 1 * time.Second
	c.RetryWaitMax = 2 * time.Second
	c.HTTPClient = &http.Client{Timeout: docDefaultTimeout}
	c.CheckRetry = docCheckRetry
	c.Backoff = docCappedBackoff
	c.Logger = nil
	return c
}

// docCappedBackoff wraps DefaultBackoff to cap Retry-After values at max.
func docCappedBackoff(min, max time.Duration, attemptNum int, resp *http.Response) time.Duration {
	wait := retryablehttp.DefaultBackoff(min, max, attemptNum, resp)
	if wait > max {
		wait = max
	}
	return wait
}

// docCheckRetry extends ErrorPropagatedRetryPolicy to also retry 408 and
// preserve status codes in error messages for 429 on exhaustion.
func docCheckRetry(ctx context.Context, resp *http.Response, err error) (bool, error) {
	if resp != nil {
		switch resp.StatusCode {
		case http.StatusRequestTimeout, http.StatusTooManyRequests:
			return true, fmt.Errorf("unexpected HTTP status %s", resp.Status)
		}
	}
	return retryablehttp.ErrorPropagatedRetryPolicy(ctx, resp, err)
}

func NewTestDocumentation(user, source string) *TestDocumentation {
	return &TestDocumentation{
		UserBaseURL:   &user,
		SourceBaseURL: &source,
		retryClient:   newDocRetryClient(),
	}
}

// SetRetryClient overrides the retry client (for tests).
func (d *TestDocumentation) SetRetryClient(c *retryablehttp.Client) {
	d.retryClient = c
}

// Load fetches documentation from SourceBaseURL. The caller's context bounds
// the total wall time; each attempt also has its own per-request timeout.
func (d *TestDocumentation) Load(ctx context.Context) error {
	app := "Test Documentation"
	url := ""
	if d.SourceBaseURL != nil {
		url = *d.SourceBaseURL
	}

	client := d.retryClient
	if client == nil {
		client = newDocRetryClient()
	}

	req, err := retryablehttp.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return fmt.Errorf("failed to create request to %s %q: %w", app, url, err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("failed to fetch %s %q: %w", app, url, err)
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil {
			log.Warnf("failed to close response body from %s %q: %v", app, url, closeErr)
		}
	}()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("unexpected HTTP status code %d to %s %q", resp.StatusCode, app, url)
	}

	// Body read failures after 200 OK are not retried — the HTTP request
	// already succeeded so retryablehttp won't trigger. Graceful degradation
	// in the caller handles these as doc-unavailable.
	resBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("failed to read response body for %s %q: %w", app, url, err)
	}
	str := string(resBody)
	d.Raw = &str
	return nil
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

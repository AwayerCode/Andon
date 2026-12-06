package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/AwayerCode/Andon/source/shared"
)

const defaultHTTPTimeout = 60 * time.Second

var defaultHTTPClient = &http.Client{
	Timeout: defaultHTTPTimeout,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	},
}

var (
	testHTTPMu      sync.RWMutex
	testHTTPClient  *http.Client
	testHTTPBaseURL string
)

// SetHTTPClientForTest overrides the HTTP client and API base URL (used by unit tests)
// and returns a restore function.
func SetHTTPClientForTest(client *http.Client, baseURL string) func() {
	testHTTPMu.Lock()
	prevClient := testHTTPClient
	prevBaseURL := testHTTPBaseURL
	testHTTPClient = client
	testHTTPBaseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	testHTTPMu.Unlock()
	return func() {
		testHTTPMu.Lock()
		testHTTPClient = prevClient
		testHTTPBaseURL = prevBaseURL
		testHTTPMu.Unlock()
	}
}

func currentHTTPClient() (*http.Client, string) {
	testHTTPMu.RLock()
	client := testHTTPClient
	baseURL := testHTTPBaseURL
	testHTTPMu.RUnlock()
	if client == nil {
		client = defaultHTTPClient
	}
	return client, baseURL
}

type repoCoords struct {
	host  string
	owner string
	repo  string
}

var (
	repoCacheMu sync.RWMutex
	repoCache   = make(map[string]repoCoords)

	tokenCacheMu sync.Mutex
	tokenEntries = make(map[string]*tokenCacheEntry)
)

type tokenCacheEntry struct {
	mu    sync.Mutex
	token string
}

type githubTarget struct {
	client     *http.Client
	graphqlURL string
	restBase   string
	token      string
	host       string
	owner      string
	repo       string
}

func resolveGitHubTarget(ctx context.Context, repoRoot string) (githubTarget, bool) {
	if shared.HasCustomCommandExecutor() {
		return githubTarget{}, false
	}

	coords, ok := resolveGitHubRepo(ctx, repoRoot)
	if !ok {
		return githubTarget{}, false
	}

	token, ok := resolveGitHubToken(ctx, coords.host)
	if !ok {
		return githubTarget{}, false
	}

	client, baseOverride := currentHTTPClient()
	var graphqlURL, restBase string
	if baseOverride != "" {
		graphqlURL = baseOverride + "/graphql"
		restBase = baseOverride
	} else if strings.EqualFold(coords.host, "github.com") {
		graphqlURL = "https://api.github.com/graphql"
		restBase = "https://api.github.com"
	} else {
		graphqlURL = "https://" + coords.host + "/api/graphql"
		restBase = "https://" + coords.host + "/api/v3"
	}

	return githubTarget{
		client:     client,
		graphqlURL: graphqlURL,
		restBase:   restBase,
		token:      token,
		host:       coords.host,
		owner:      coords.owner,
		repo:       coords.repo,
	}, true
}

func resolveGitHubRepo(ctx context.Context, repoRoot string) (repoCoords, bool) {
	if ghRepo := strings.TrimSpace(os.Getenv("GH_REPO")); ghRepo != "" {
		parts := strings.Split(strings.Trim(ghRepo, "/"), "/")
		switch len(parts) {
		case 2:
			if parts[0] != "" && parts[1] != "" {
				host := strings.TrimSpace(os.Getenv("GH_HOST"))
				if host == "" {
					host = "github.com"
				}
				return repoCoords{host: host, owner: parts[0], repo: parts[1]}, true
			}
		case 3:
			if parts[0] != "" && parts[1] != "" && parts[2] != "" {
				return repoCoords{host: parts[0], owner: parts[1], repo: parts[2]}, true
			}
		}
		return repoCoords{}, false
	}

	cacheKey := strings.TrimSpace(repoRoot)
	if cacheKey != "" {
		repoCacheMu.RLock()
		cached, ok := repoCache[cacheKey]
		repoCacheMu.RUnlock()
		if ok {
			return cached, true
		}
	}

	out, _, err := shared.RunCommand(ctx, repoRoot, "git", "remote", "get-url", "origin")
	if err != nil {
		return repoCoords{}, false
	}
	coords, ok := parseGitHubRemote(out)
	if !ok {
		return repoCoords{}, false
	}
	if cacheKey != "" {
		repoCacheMu.Lock()
		repoCache[cacheKey] = coords
		repoCacheMu.Unlock()
	}
	return coords, true
}

func parseGitHubRemote(raw string) (repoCoords, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return repoCoords{}, false
	}

	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return repoCoords{}, false
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" && scheme != "ssh" && scheme != "git" {
			return repoCoords{}, false
		}
		host := u.Hostname()
		if scheme == "http" || scheme == "https" {
			host = u.Host
		}
		if host == "" {
			return repoCoords{}, false
		}
		owner, repo, ok := splitOwnerRepoPath(u.Path)
		if !ok {
			return repoCoords{}, false
		}
		return repoCoords{host: host, owner: owner, repo: repo}, true
	}

	// SCP-like syntax: [user@]host:owner/repo(.git)
	colonIdx := strings.IndexByte(raw, ':')
	slashIdx := strings.IndexByte(raw, '/')
	if colonIdx > 0 && (slashIdx < 0 || colonIdx < slashIdx) {
		hostPart := raw[:colonIdx]
		if atIdx := strings.LastIndexByte(hostPart, '@'); atIdx >= 0 {
			hostPart = hostPart[atIdx+1:]
		}
		hostPart = strings.TrimSpace(hostPart)
		if hostPart == "" {
			return repoCoords{}, false
		}
		owner, repo, ok := splitOwnerRepoPath(raw[colonIdx+1:])
		if !ok {
			return repoCoords{}, false
		}
		return repoCoords{host: hostPart, owner: owner, repo: repo}, true
	}

	return repoCoords{}, false
}

func splitOwnerRepoPath(rawPath string) (string, string, bool) {
	p := strings.Trim(strings.TrimSpace(rawPath), "/")
	p = strings.TrimSuffix(p, ".git")
	p = strings.Trim(p, "/")
	parts := strings.Split(p, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func resolveGitHubToken(ctx context.Context, host string) (string, bool) {
	if host != "" && !strings.EqualFold(host, "github.com") {
		if tok := strings.TrimSpace(os.Getenv("GH_ENTERPRISE_TOKEN")); tok != "" {
			return tok, true
		}
	}
	if tok := strings.TrimSpace(os.Getenv("GH_TOKEN")); tok != "" {
		return tok, true
	}
	if tok := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); tok != "" {
		return tok, true
	}

	hostKey := strings.ToLower(strings.TrimSpace(host))
	if hostKey == "" {
		hostKey = "github.com"
	}

	tokenCacheMu.Lock()
	entry, ok := tokenEntries[hostKey]
	if !ok {
		entry = &tokenCacheEntry{}
		tokenEntries[hostKey] = entry
	}
	tokenCacheMu.Unlock()

	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.token != "" {
		return entry.token, true
	}

	args := []string{"auth", "token"}
	if hostKey != "github.com" {
		args = append(args, "--hostname", hostKey)
	}
	out, _, err := shared.RunCommand(ctx, "", "gh", args...)
	if err != nil {
		return "", false
	}
	tok := strings.TrimSpace(out)
	if tok == "" {
		return "", false
	}
	entry.token = tok
	return tok, true
}

type httpAPIError struct {
	StatusCode int
	Message    string
	GraphQL    bool
}

func (e *httpAPIError) Error() string {
	if e.GraphQL {
		return fmt.Sprintf("GitHub GraphQL error: %s", e.Message)
	}
	return fmt.Sprintf("GitHub API HTTP %d: %s", e.StatusCode, e.Message)
}

type graphQLEnvelope struct {
	Data   json.RawMessage `json:"data"`
	Errors []struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"errors"`
}

func (t githubTarget) doGraphQL(ctx context.Context, query string, variables map[string]any, out any, retryReads bool) error {
	payload := map[string]any{
		"query":     query,
		"variables": variables,
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("failed to marshal GraphQL request: %w", err)
	}

	execOnce := func() error {
		respBytes, statusCode, err := t.doRequest(ctx, http.MethodPost, t.graphqlURL, bodyBytes)
		if err != nil {
			return err
		}
		if statusCode >= 400 {
			return parseHTTPError(statusCode, respBytes)
		}
		var env graphQLEnvelope
		if err := json.Unmarshal(respBytes, &env); err != nil {
			return fmt.Errorf("failed to decode GraphQL response: %w", err)
		}
		if len(env.Errors) > 0 {
			msgs := make([]string, 0, len(env.Errors))
			for _, ge := range env.Errors {
				msg := strings.TrimSpace(ge.Message)
				if ge.Type != "" && msg != "" {
					msgs = append(msgs, fmt.Sprintf("%s: %s", ge.Type, msg))
				} else if msg != "" {
					msgs = append(msgs, msg)
				} else if ge.Type != "" {
					msgs = append(msgs, ge.Type)
				}
			}
			return &httpAPIError{
				StatusCode: statusCode,
				Message:    strings.Join(msgs, "; "),
				GraphQL:    true,
			}
		}
		if out != nil && len(env.Data) > 0 {
			if err := json.Unmarshal(env.Data, out); err != nil {
				return fmt.Errorf("failed to decode GraphQL data payload: %w", err)
			}
		}
		return nil
	}

	if retryReads {
		return doReadWithRetry(ctx, execOnce)
	}
	return execOnce()
}

func (t githubTarget) doREST(ctx context.Context, method, path string, reqBody, out any) (int, error) {
	var bodyBytes []byte
	if reqBody != nil {
		var err error
		bodyBytes, err = json.Marshal(reqBody)
		if err != nil {
			return 0, fmt.Errorf("failed to marshal REST request: %w", err)
		}
	}

	endpoint := t.restBase + path
	execOnce := func() (int, error) {
		respBytes, statusCode, err := t.doRequest(ctx, method, endpoint, bodyBytes)
		if err != nil {
			return statusCode, err
		}
		if statusCode >= 400 {
			return statusCode, parseHTTPError(statusCode, respBytes)
		}
		if out != nil && len(bytes.TrimSpace(respBytes)) > 0 {
			if err := json.Unmarshal(respBytes, out); err != nil {
				return statusCode, fmt.Errorf("failed to decode GitHub REST response: %w", err)
			}
		}
		return statusCode, nil
	}

	if method == http.MethodGet {
		var status int
		err := doReadWithRetry(ctx, func() error {
			var innerErr error
			status, innerErr = execOnce()
			return innerErr
		})
		return status, err
	}
	return execOnce()
}

func (t githubTarget) doRequest(ctx context.Context, method, endpoint string, bodyBytes []byte) ([]byte, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var bodyReader io.Reader
	if bodyBytes != nil {
		bodyReader = bytes.NewReader(bodyBytes)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bodyReader)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to create HTTP request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+t.token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "andon")
	if bodyBytes != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := t.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return respBytes, resp.StatusCode, nil
}

func parseHTTPError(statusCode int, body []byte) error {
	var parsed struct {
		Message string `json:"message"`
		Errors  []struct {
			Resource string `json:"resource"`
			Field    string `json:"field"`
			Code     string `json:"code"`
			Message  string `json:"message"`
		} `json:"errors"`
	}
	msg := strings.TrimSpace(string(body))
	if err := json.Unmarshal(body, &parsed); err == nil && parsed.Message != "" {
		var parts []string
		parts = append(parts, parsed.Message)
		for _, item := range parsed.Errors {
			if item.Message != "" {
				parts = append(parts, item.Message)
			} else if item.Code != "" {
				parts = append(parts, strings.TrimSpace(item.Resource+" "+item.Field+" "+item.Code))
			}
		}
		msg = strings.Join(parts, ": ")
	}
	if msg == "" {
		msg = http.StatusText(statusCode)
	}
	return &httpAPIError{
		StatusCode: statusCode,
		Message:    msg,
	}
}

func doReadWithRetry(ctx context.Context, fn func() error) error {
	const maxAttempts = 3
	var err error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt) * 350 * time.Millisecond
			if ctx != nil {
				select {
				case <-ctx.Done():
					return err
				case <-time.After(delay):
				}
			} else {
				time.Sleep(delay)
			}
		}
		err = fn()
		if err == nil || !isTransientHTTPError(err) || (ctx != nil && ctx.Err() != nil) {
			return err
		}
	}
	return err
}

func isTransientHTTPError(err error) bool {
	if err == nil {
		return false
	}
	var apiErr *httpAPIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode == http.StatusBadGateway ||
			apiErr.StatusCode == http.StatusServiceUnavailable ||
			apiErr.StatusCode == http.StatusGatewayTimeout
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, needle := range []string{
		"tls handshake timeout",
		"i/o timeout",
		"connection reset by peer",
		"unexpected eof",
		": eof",
		"http 502",
		"http 503",
		"http 504",
		"bad gateway",
		"service unavailable",
		"gateway timeout",
		"temporary failure in name resolution",
	} {
		if strings.Contains(msg, needle) {
			return true
		}
	}
	return false
}

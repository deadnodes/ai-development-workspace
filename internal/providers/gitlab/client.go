// Package gitlab implements read-only GitLab API v4 observations.
package gitlab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/secretfile"
)

var ErrUnsupported = errors.New("unsupported GitLab operation")

var _ delivery.Provider = (*Provider)(nil)
var _ delivery.ScopedGitObserver = (*Provider)(nil)
var _ delivery.PullRequestObserver = (*Provider)(nil)
var _ delivery.CommitHistoryObserver = (*Provider)(nil)
var _ delivery.PullRequestHistoryObserver = (*Provider)(nil)
var _ delivery.CommitStatusObserver = (*Provider)(nil)

type Provider struct {
	client   *http.Client
	caMu     sync.Mutex
	caClient map[string]*http.Client
}

func New() *Provider { return NewWithClient(nil) }
func NewWithClient(h *http.Client) *Provider {
	if h == nil {
		h = &http.Client{}
	}
	c := *h
	c.Timeout = 30 * time.Second
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Provider{client: &c, caClient: map[string]*http.Client{}}
}
func readSecret(ref string) ([]byte, error) {
	if !strings.HasPrefix(ref, "file:") {
		return nil, errors.New("GitLab secret must use file:")
	}
	name := strings.TrimPrefix(ref, "file:")
	if !filepath.IsAbs(name) {
		return nil, errors.New("invalid GitLab secret reference")
	}
	root := os.Getenv("RCP_SECRET_DIR")
	if root == "" {
		root = "/run/secrets"
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, errors.New("GitLab secret directory unavailable")
	}
	name, err = filepath.Abs(name)
	if err != nil {
		return nil, errors.New("invalid GitLab secret reference")
	}
	rel, err := filepath.Rel(root, name)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("GitLab secret unavailable")
	}
	if filepath.Dir(rel) != "." {
		return nil, errors.New("GitLab secrets must be direct children of RCP_SECRET_DIR")
	}
	// Keep the configured child name: secretfile.Read confines symlink traversal
	// to RCP_SECRET_DIR, including Kubernetes' ..data projected-secret links.
	return secretfile.Read(rel)
}
func credential(ref string) (string, error) {
	b, e := readSecret(ref)
	v := strings.TrimSpace(string(b))
	if e != nil || len(b) > 65536 || v == "" || strings.ContainsAny(v, "\r\n") {
		return "", errors.New("GitLab credential unavailable")
	}
	return v, nil
}
func base(c delivery.Connection) (string, error) {
	s := strings.TrimRight(c.APIURL, "/")
	u, e := url.Parse(s)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid GitLab base URL")
	}
	p := strings.TrimRight(u.Path, "/")
	if p == "" {
		p = ""
	}
	return u.Scheme + "://" + u.Host + p + "/api/v4", nil
}
func (p *Provider) httpClient(c delivery.Connection) (*http.Client, error) {
	if c.CARef == "" {
		return p.client, nil
	}
	pem, e := readSecret(c.CARef)
	if e != nil || len(pem) > 1<<20 {
		return nil, errors.New("GitLab CA unavailable")
	}
	digest := sha256.Sum256(pem)
	cacheKey := c.CARef + ":" + fmt.Sprintf("%x", digest[:])
	p.caMu.Lock()
	defer p.caMu.Unlock()
	if client := p.caClient[cacheKey]; client != nil {
		return client, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid GitLab CA PEM")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if p.client.Transport != nil {
		if t, ok := p.client.Transport.(*http.Transport); ok {
			tr = t.Clone()
		}
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	} else {
		tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	}
	tr.TLSClientConfig.RootCAs = pool
	tr.TLSClientConfig.InsecureSkipVerify = false
	h := *p.client
	h.Transport = tr
	p.caClient[cacheKey] = &h
	return &h, nil
}
func (p *Provider) request(ctx context.Context, c delivery.Connection, method, endpoint string, out any) error {
	path := endpoint
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	failure := func(kind string) error { return fmt.Errorf("GitLab %s %s: %s", method, path, kind) }
	t, e := credential(c.TokenRef)
	if e != nil {
		return failure("credential unavailable")
	}
	b, e := base(c)
	if e != nil {
		return failure("invalid base URL")
	}
	h, e := p.httpClient(c)
	if e != nil {
		return failure("TLS configuration failure")
	}
	u, e := url.Parse(b + endpoint)
	if e != nil {
		return failure("invalid request")
	}
	req, e := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if e != nil {
		return failure("invalid request")
	}
	req.Header.Set("PRIVATE-TOKEN", t)
	req.Header.Set("Accept", "application/json")
	res, e := h.Do(req)
	if e != nil {
		kind := "connection failure"
		var networkError net.Error
		if errors.Is(e, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(e, &networkError) && networkError.Timeout() {
			kind = "timeout"
		}
		return failure(kind)
	}
	defer res.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if e != nil || len(raw) > 4<<20 {
		if len(raw) > 4<<20 {
			return failure("response too large")
		}
		return failure("response read failure")
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return &delivery.RateLimitError{RetryAfter: retryAfter(res.Header.Get("Retry-After"), time.Now()), Err: &APIError{Status: res.StatusCode, Method: method, Path: path}}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return &APIError{Status: res.StatusCode, Method: method, Path: path}
	}
	if bytes.Contains(raw, []byte(t)) {
		return failure("invalid response")
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return failure("invalid response")
	}
	return nil
}

// retryAfter reads seconds or an HTTP date: one minute when absent, at most 15.
func retryAfter(value string, now time.Time) time.Duration {
	wait := time.Minute
	if seconds, err := strconv.Atoi(value); err == nil {
		wait = time.Duration(min(max(seconds, 1), 900)) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		wait = at.Sub(now)
	}
	return min(max(wait, time.Second), 15*time.Minute)
}

type APIError struct {
	Status int
	Method string
	Path   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("GitLab %s %s: HTTP %d", e.Method, e.Path, e.Status)
}
func (e *APIError) Is(target error) bool { return target == delivery.ErrNotFound && e.Status == 404 }
func projectPath(v string) string {
	parts := strings.Split(v, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return strings.Join(parts, "%2F")
}
func (p *Provider) list(ctx context.Context, c delivery.Connection, path string) ([]json.RawMessage, error) {
	var all []json.RawMessage
	for page := 1; page <= 100; page++ {
		var rows []json.RawMessage
		ep := path
		sep := "?"
		if strings.Contains(ep, "?") {
			sep = "&"
		}
		ep += sep + "per_page=100&page=" + strconv.Itoa(page)
		if e := p.request(ctx, c, "GET", ep, &rows); e != nil {
			return nil, e
		}
		all = append(all, rows...)
		if len(rows) < 100 {
			return all, nil
		}
	}
	return nil, errors.New("GitLab pagination exceeded bounds")
}
func (p *Provider) TestConnection(ctx context.Context, c delivery.Connection) error {
	var v any
	return p.request(ctx, c, "GET", "/user", &v)
}
func (p *Provider) DiscoverRepositories(ctx context.Context, c delivery.Connection) ([]delivery.RepositoryInfo, error) {
	rows, e := p.list(ctx, c, "/projects?membership=true&order_by=id&sort=asc")
	if e != nil {
		return nil, e
	}
	out := make([]delivery.RepositoryInfo, 0, len(rows))
	for _, r := range rows {
		var v struct {
			ID         int64  `json:"id"`
			Path       string `json:"path_with_namespace"`
			Default    string `json:"default_branch"`
			URL        string `json:"http_url_to_repo"`
			Visibility string `json:"visibility"`
		}
		if json.Unmarshal(r, &v) != nil {
			continue
		}
		out = append(out, delivery.RepositoryInfo{ID: v.ID, FullName: v.Path, DefaultBranch: v.Default, URL: v.URL, Private: v.Visibility != "public"})
	}
	return out, nil
}
func (p *Provider) Branches(ctx context.Context, c delivery.Connection, repo string) ([]delivery.BranchInfo, error) {
	rows, e := p.list(ctx, c, "/projects/"+projectPath(repo)+"/repository/branches")
	if e != nil {
		return nil, e
	}
	out := make([]delivery.BranchInfo, 0, len(rows))
	for _, r := range rows {
		var v struct {
			Name      string `json:"name"`
			Protected bool   `json:"protected"`
			Commit    struct {
				ID string `json:"id"`
			} `json:"commit"`
		}
		if json.Unmarshal(r, &v) == nil {
			out = append(out, delivery.BranchInfo{Name: v.Name, SHA: v.Commit.ID, Protected: v.Protected})
		}
	}
	return out, nil
}
func (p *Provider) ObserveBranch(ctx context.Context, c delivery.Connection, repo, branch string) (delivery.BranchInfo, error) {
	var v struct {
		Name      string `json:"name"`
		Protected bool   `json:"protected"`
		Commit    struct {
			ID string `json:"id"`
		} `json:"commit"`
	}
	e := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/repository/branches/"+url.PathEscape(branch), &v)
	return delivery.BranchInfo{Name: v.Name, SHA: v.Commit.ID, Protected: v.Protected}, e
}

type gitCommit struct {
	ID            string    `json:"id"`
	Message       string    `json:"message"`
	AuthoredDate  time.Time `json:"authored_date"`
	CommittedDate time.Time `json:"committed_date"`
	URL           string    `json:"web_url"`
	AuthorName    string    `json:"author_name"`
}

var fullSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

const (
	compareCommitPageBound = 100
	compareCommitPageSize  = 100
)

func (p *Provider) commitRangePage(ctx context.Context, c delivery.Connection, repo, from, to string, page int) ([]gitCommit, error) {
	var rows []gitCommit
	err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/repository/commits?ref_name="+url.QueryEscape(from+".."+to)+"&per_page="+strconv.Itoa(compareCommitPageSize)+"&page="+strconv.Itoa(page), &rows)
	return rows, err
}

func (p *Provider) commitRange(ctx context.Context, c delivery.Connection, repo, from, to string) ([]gitCommit, error) {
	var commits []gitCommit
	for page := 1; page <= compareCommitPageBound; page++ {
		rows, err := p.commitRangePage(ctx, c, repo, from, to, page)
		if err != nil {
			return nil, err
		}
		commits = append(commits, rows...)
		if len(rows) < compareCommitPageSize {
			return commits, nil
		}
	}
	return nil, errors.New("GitLab GET /projects/:id/repository/commits: pagination exceeded 100 pages")
}

func (p *Provider) resolveRef(ctx context.Context, c delivery.Connection, repo, ref string) (string, error) {
	if fullSHA.MatchString(ref) {
		return ref, nil
	}
	branch, err := p.ObserveBranch(ctx, c, repo, ref)
	if err != nil {
		return "", err
	}
	if branch.SHA == "" {
		return "", errors.New("GitLab branch has no commit SHA")
	}
	return branch.SHA, nil
}

func (p *Provider) Compare(ctx context.Context, c delivery.Connection, repo, base, head string) (delivery.CompareResult, error) {
	baseSHA, e := p.resolveRef(ctx, c, repo, base)
	if e != nil {
		return delivery.CompareResult{}, e
	}
	headSHA, e := p.resolveRef(ctx, c, repo, head)
	if e != nil {
		return delivery.CompareResult{}, e
	}
	forward, e := p.commitRange(ctx, c, repo, baseSHA, headSHA)
	if e != nil {
		return delivery.CompareResult{}, e
	}
	// One page is enough: callers only need to know whether the head is behind,
	// and an old branch may be thousands of commits behind.
	missing, e := p.commitRangePage(ctx, c, repo, headSHA, baseSHA, 1)
	if e != nil {
		return delivery.CompareResult{}, e
	}
	out := delivery.CompareResult{Commits: []delivery.CommitInfo{}, BaseSHA: baseSHA, HeadSHA: headSHA, Ahead: len(forward), Behind: len(missing), BehindTruncated: len(missing) == compareCommitPageSize}
	switch {
	case out.Ahead > 0 && out.Behind > 0:
		out.Status = "diverged"
	case out.Ahead > 0:
		out.Status = "ahead"
	case out.Behind > 0:
		out.Status = "behind"
	default:
		out.Status = "identical"
	}
	for i := range forward {
		x := forward[len(forward)-1-i]
		out.Commits = append(out.Commits, delivery.CommitInfo{SHA: x.ID, Message: x.Message, Author: x.AuthorName, AuthoredAt: x.AuthoredDate, URL: x.URL})
	}
	return out, nil
}

type mergeRequestAPI struct {
	IID             int       `json:"iid"`
	SourceProjectID int64     `json:"source_project_id"`
	URL             string    `json:"web_url"`
	Title           string    `json:"title"`
	Description     string    `json:"description"`
	State           string    `json:"state"`
	Draft           bool      `json:"draft"`
	SourceBranch    string    `json:"source_branch"`
	TargetBranch    string    `json:"target_branch"`
	SHA             string    `json:"sha"`
	MergeSHA        string    `json:"merge_commit_sha"`
	SquashSHA       string    `json:"squash_commit_sha"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	MergedAt        time.Time `json:"merged_at"`
	Author          struct {
		Username string `json:"username"`
	} `json:"author"`
	MergedBy struct {
		Username string `json:"username"`
	} `json:"merged_by"`
	MergeUser struct {
		Username string `json:"username"`
	} `json:"merge_user"`
}

func mrObservation(v mergeRequestAPI) delivery.PullRequestObservation {
	mergeSHA := v.MergeSHA
	if strings.EqualFold(v.State, "merged") {
		mergeSHA = firstNonEmpty(v.MergeSHA, v.SquashSHA, v.SHA)
	}
	mergedBy := v.MergeUser.Username
	if mergedBy == "" {
		mergedBy = v.MergedBy.Username
	}
	return delivery.PullRequestObservation{Number: v.IID, URL: v.URL, Title: v.Title, State: normalizeMRState(v.State), Head: v.SourceBranch, Base: v.TargetBranch, HeadSHA: v.SHA, MergeSHA: mergeSHA, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, MergedAt: v.MergedAt, Draft: v.Draft, Author: v.Author.Username, MergedBy: mergedBy, SquashSHA: v.SquashSHA, Description: v.Description}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func normalizeMRState(state string) string {
	switch strings.ToLower(state) {
	case "opened":
		return "open"
	case "merged":
		return "merged"
	case "closed", "locked":
		return "closed"
	default:
		return "unknown"
	}
}

func (p *Provider) DiscoverBranchPullRequests(ctx context.Context, c delivery.Connection, repo, branch string) ([]delivery.PullRequestObservation, error) {
	attachedProjectID, parseErr := strconv.ParseInt(repo, 10, 64)
	if parseErr != nil || attachedProjectID <= 0 {
		var project struct {
			ID int64 `json:"id"`
		}
		if err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo), &project); err != nil {
			return nil, err
		}
		attachedProjectID = project.ID
	}
	if attachedProjectID <= 0 {
		return nil, errors.New("GitLab project identity unavailable")
	}
	rows, err := p.list(ctx, c, "/projects/"+projectPath(repo)+"/merge_requests?state=all&source_branch="+url.QueryEscape(branch))
	if err != nil {
		return nil, err
	}
	out := make([]delivery.PullRequestObservation, 0, len(rows))
	for _, row := range rows {
		var v mergeRequestAPI
		if json.Unmarshal(row, &v) == nil && v.SourceProjectID == attachedProjectID {
			out = append(out, mrObservation(v))
		}
	}
	return out, nil
}

func (p *Provider) ObservePullRequest(ctx context.Context, c delivery.Connection, repo string, iid int) (delivery.PullRequestObservation, error) {
	if iid <= 0 {
		return delivery.PullRequestObservation{}, errors.New("invalid merge request IID")
	}
	var v mergeRequestAPI
	if err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/merge_requests/"+strconv.Itoa(iid), &v); err != nil {
		return delivery.PullRequestObservation{}, err
	}
	out := mrObservation(v)
	var approvals struct {
		Approved          *bool `json:"approved"`
		ApprovalsLeft     *int  `json:"approvals_left"`
		ApprovalsRequired *int  `json:"approvals_required"`
		ApprovedBy        []struct {
			User struct {
				Username string `json:"username"`
			} `json:"user"`
		} `json:"approved_by"`
	}
	err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/merge_requests/"+strconv.Itoa(iid)+"/approvals", &approvals)
	if err != nil {
		var api *APIError
		if errors.As(err, &api) && (api.Status == 403 || api.Status == 404) {
			out.ApprovalState = "unknown"
			return out, nil
		}
		return delivery.PullRequestObservation{}, err
	}
	out.ApprovalsCount = len(approvals.ApprovedBy)
	out.Approvers = make([]string, 0, 20)
	for _, a := range approvals.ApprovedBy {
		if a.User.Username != "" && len(out.Approvers) < 20 {
			out.Approvers = append(out.Approvers, a.User.Username)
		}
	}
	switch {
	case approvals.Approved != nil:
		if *approvals.Approved {
			out.ApprovalState = "approved"
		} else {
			out.ApprovalState = "not_approved"
		}
	case approvals.ApprovalsLeft != nil:
		if *approvals.ApprovalsLeft == 0 {
			out.ApprovalState = "approved"
		} else if *approvals.ApprovalsLeft > 0 {
			out.ApprovalState = "not_approved"
		}
	default:
		out.ApprovalState = "unknown"
	}
	return out, nil
}

// ListUpdatedPullRequests includes merge requests from forks: they target this project.
func (p *Provider) ListUpdatedPullRequests(ctx context.Context, c delivery.Connection, repo string, updatedAfter time.Time, page int) ([]delivery.PullRequestObservation, bool, error) {
	var rows []mergeRequestAPI
	query := url.Values{"state": {"all"}, "scope": {"all"}, "order_by": {"updated_at"}, "sort": {"asc"}, "updated_after": {updatedAfter.UTC().Format(time.RFC3339Nano)}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
	if err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/merge_requests?"+query.Encode(), &rows); err != nil {
		return nil, false, err
	}
	out := make([]delivery.PullRequestObservation, 0, len(rows))
	for _, row := range rows {
		if row.IID <= 0 || row.UpdatedAt.IsZero() {
			return nil, false, errors.New("invalid GitLab response")
		}
		out = append(out, mrObservation(row))
	}
	return out, len(rows) >= 100, nil
}

// PullRequestCommits returns at most 2000 commits, newest first. Only the first
// 250 keep their text; the SHA of the others tells which merge request brought them.
func (p *Provider) PullRequestCommits(ctx context.Context, c delivery.Connection, repo string, number int) ([]delivery.CommitInfo, error) {
	const limit, withText = 2000, 250
	out := []delivery.CommitInfo{}
	for page := 1; len(out) < limit; page++ {
		var rows []gitCommit
		if err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/merge_requests/"+strconv.Itoa(number)+"/commits?per_page=100&page="+strconv.Itoa(page), &rows); err != nil {
			return nil, err
		}
		for _, x := range rows {
			commit := delivery.CommitInfo{SHA: x.ID}
			if len(out) < withText {
				commit = delivery.CommitInfo{SHA: x.ID, Message: x.Message, Author: x.AuthorName, AuthoredAt: x.AuthoredDate, URL: x.URL}
			}
			out = append(out, commit)
		}
		if len(rows) < 100 {
			break
		}
	}
	return out[:min(len(out), limit)], nil
}

func (p *Provider) CommitExists(ctx context.Context, c delivery.Connection, repo, sha string) (bool, error) {
	err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/repository/commits/"+url.PathEscape(sha)+"?stats=false", nil)
	if errors.Is(err, delivery.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

func (p *Provider) ListCommits(ctx context.Context, c delivery.Connection, repo, from, to string, since time.Time, page int) ([]delivery.CommitInfo, bool, error) {
	query := url.Values{"ref_name": {to}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
	if from != "" {
		query.Set("ref_name", from+".."+to)
	} else if !since.IsZero() {
		query.Set("since", since.UTC().Format(time.RFC3339))
	}
	var rows []gitCommit
	if err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/repository/commits?"+query.Encode(), &rows); err != nil {
		return nil, false, err
	}
	out := make([]delivery.CommitInfo, 0, len(rows))
	for _, x := range rows {
		if !fullSHA.MatchString(x.ID) {
			return nil, false, errors.New("invalid GitLab response")
		}
		out = append(out, delivery.CommitInfo{SHA: x.ID, Message: x.Message, Author: x.AuthorName, AuthoredAt: x.AuthoredDate, CommittedAt: x.CommittedDate, URL: x.URL})
	}
	return out, len(rows) >= 100, nil
}

func normalizeStatus(v string) string {
	switch strings.ToLower(v) {
	case "created", "pending", "preparing", "waiting_for_resource", "scheduled", "manual":
		return "pending"
	case "skipped":
		return "skipped"
	case "running", "pre_commit", "post_commit":
		return "running"
	case "success":
		return "passed"
	case "failed":
		return "failed"
	case "canceled", "cancelled":
		return "canceled"
	default:
		return "unknown"
	}
}

func (p *Provider) CommitStatus(ctx context.Context, c delivery.Connection, repo, sha string) (delivery.CommitStatusSummary, error) {
	if !fullSHA.MatchString(sha) {
		return delivery.CommitStatusSummary{}, errors.New("invalid GitLab commit SHA")
	}
	var rawStatuses []struct {
		ID        int64     `json:"id"`
		Name      string    `json:"name"`
		Status    string    `json:"status"`
		URL       string    `json:"target_url"`
		CreatedAt time.Time `json:"created_at"`
		// GitLab's commit-status entity exposes the owning pipeline as a flat
		// pipeline_id; jobs of a pipeline are summarised by the pipeline itself.
		PipelineID int64 `json:"pipeline_id"`
	}
	if err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/repository/commits/"+url.PathEscape(sha)+"/statuses?per_page=50", &rawStatuses); err != nil {
		return delivery.CommitStatusSummary{}, err
	}
	var rawPipelines []struct {
		ID        int64     `json:"id"`
		URL       string    `json:"web_url"`
		Status    string    `json:"status"`
		Ref       string    `json:"ref"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := p.request(ctx, c, "GET", "/projects/"+projectPath(repo)+"/pipelines?sha="+url.QueryEscape(sha)+"&order_by=updated_at&sort=desc&per_page=10", &rawPipelines); err != nil {
		return delivery.CommitStatusSummary{}, err
	}
	out := delivery.CommitStatusSummary{SHA: sha, State: "unknown", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}
	if len(rawStatuses) > 50 {
		rawStatuses = rawStatuses[:50]
	}
	if len(rawPipelines) > 10 {
		rawPipelines = rawPipelines[:10]
	}
	for _, x := range rawPipelines {
		out.Pipelines = append(out.Pipelines, delivery.PipelineSummary{ID: x.ID, URL: x.URL, Status: normalizeStatus(x.Status), Ref: x.Ref, UpdatedAt: x.UpdatedAt})
	}
	sort.Slice(out.Pipelines, func(i, j int) bool {
		if out.Pipelines[i].ID != out.Pipelines[j].ID {
			return out.Pipelines[i].ID > out.Pipelines[j].ID
		}
		return out.Pipelines[i].UpdatedAt.After(out.Pipelines[j].UpdatedAt)
	})
	latestStatuses := map[string]struct {
		item    delivery.CommitStatusItem
		id      int64
		created time.Time
	}{}
	for _, x := range rawStatuses {
		// Pipeline job statuses are represented by the pipeline itself. Keep only
		// independent commit statuses, selecting the newest observation per name.
		if x.PipelineID != 0 {
			continue
		}
		old, ok := latestStatuses[x.Name]
		if !ok || x.ID > old.id || (x.ID == old.id && x.CreatedAt.After(old.created)) {
			latestStatuses[x.Name] = struct {
				item    delivery.CommitStatusItem
				id      int64
				created time.Time
			}{delivery.CommitStatusItem{Name: x.Name, Status: normalizeStatus(x.Status), URL: x.URL}, x.ID, x.CreatedAt}
		}
	}
	statusNames := make([]string, 0, len(latestStatuses))
	for name := range latestStatuses {
		statusNames = append(statusNames, name)
	}
	sort.Strings(statusNames)
	for _, name := range statusNames {
		out.Statuses = append(out.Statuses, latestStatuses[name].item)
	}
	if len(out.Statuses) > 50 {
		out.Statuses = out.Statuses[:50]
	}
	states := []string{}
	if len(out.Pipelines) > 0 {
		states = append(states, out.Pipelines[0].Status)
	}
	for _, x := range out.Statuses {
		states = append(states, x.Status)
	}
	out.State = aggregateStatus(states)
	return out, nil
}

func aggregateStatus(states []string) string {
	contains := func(want string) bool {
		for _, state := range states {
			if state == want {
				return true
			}
		}
		return false
	}
	for _, state := range []string{"failed", "running", "pending", "unknown", "canceled", "passed"} {
		if contains(state) {
			return state
		}
	}
	if len(states) > 0 && contains("skipped") {
		for _, state := range states {
			if state != "skipped" {
				return "unknown"
			}
		}
		return "skipped"
	}
	return "unknown"
}
func (*Provider) Dispatch(context.Context, delivery.Connection, delivery.BuildRequest) (delivery.DispatchResult, error) {
	return delivery.DispatchResult{}, ErrUnsupported
}
func (*Provider) FindRun(context.Context, delivery.Connection, delivery.BuildRequest) (delivery.RunResult, error) {
	return delivery.RunResult{}, ErrUnsupported
}
func (*Provider) InspectArtifact(context.Context, delivery.Connection, delivery.ArtifactRequest) (delivery.ArtifactResult, error) {
	return delivery.ArtifactResult{}, ErrUnsupported
}
func (*Provider) ReadGitOps(context.Context, delivery.Connection, delivery.GitOpsRequest) (delivery.GitOpsSnapshot, error) {
	return delivery.GitOpsSnapshot{}, ErrUnsupported
}
func (*Provider) ApplyGitOps(context.Context, delivery.Connection, delivery.GitOpsApply) (delivery.GitOpsResult, error) {
	return delivery.GitOpsResult{}, ErrUnsupported
}

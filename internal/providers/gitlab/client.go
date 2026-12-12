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
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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
	t, e := credential(c.TokenRef)
	if e != nil {
		return e
	}
	b, e := base(c)
	if e != nil {
		return e
	}
	h, e := p.httpClient(c)
	if e != nil {
		return e
	}
	u, e := url.Parse(b + endpoint)
	if e != nil {
		return errors.New("invalid GitLab request")
	}
	req, e := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if e != nil {
		return errors.New("invalid GitLab request")
	}
	req.Header.Set("PRIVATE-TOKEN", t)
	req.Header.Set("Accept", "application/json")
	res, e := h.Do(req)
	if e != nil {
		return errors.New("GitLab request failed")
	}
	defer res.Body.Close()
	raw, e := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if e != nil || len(raw) > 4<<20 {
		return errors.New("GitLab response exceeds bounds")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return &APIError{res.StatusCode}
	}
	if bytes.Contains(raw, []byte(t)) {
		return errors.New("invalid GitLab response")
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return errors.New("invalid GitLab response")
	}
	return nil
}

type APIError struct{ Status int }

func (e *APIError) Error() string        { return fmt.Sprintf("GitLab returned HTTP %d", e.Status) }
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
	ID           string    `json:"id"`
	Message      string    `json:"message"`
	AuthoredDate time.Time `json:"authored_date"`
	URL          string    `json:"web_url"`
	AuthorName   string    `json:"author_name"`
}

var fullSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

type compareResponse struct {
	CompareTimeout bool        `json:"compare_timeout"`
	Commits        []gitCommit `json:"commits"`
}

// GitLab caps unauthenticated comparisons at 100 commits; authenticated requests return all commits.
// This client always sends PRIVATE-TOKEN. See https://docs.gitlab.com/api/repositories/#compare-branches-tags-or-commits.
func (p *Provider) compareRefs(ctx context.Context, c delivery.Connection, repo, from, to string) (compareResponse, error) {
	var result compareResponse
	ep := "/projects/" + projectPath(repo) + "/repository/compare?from=" + url.QueryEscape(from) + "&to=" + url.QueryEscape(to) + "&straight=true"
	if err := p.request(ctx, c, "GET", ep, &result); err != nil {
		return compareResponse{}, err
	}
	// GitLab documents compare_timeout as affecting diff completeness; the
	// commits array remains complete for authenticated requests and drives counts.
	return result, nil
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
	forward, e := p.compareRefs(ctx, c, repo, base, head)
	if e != nil {
		return delivery.CompareResult{}, e
	}
	backward, e := p.compareRefs(ctx, c, repo, head, base)
	if e != nil {
		return delivery.CompareResult{}, e
	}
	out := delivery.CompareResult{Commits: []delivery.CommitInfo{}, BaseSHA: baseSHA, HeadSHA: headSHA, Ahead: len(forward.Commits), Behind: len(backward.Commits)}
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
	for _, x := range forward.Commits {
		out.Commits = append(out.Commits, delivery.CommitInfo{SHA: x.ID, Message: x.Message, Author: x.AuthorName, AuthoredAt: x.AuthoredDate, URL: x.URL})
	}
	return out, nil
}
func (p *Provider) DiscoverBranchPullRequests(context.Context, delivery.Connection, string, string) ([]delivery.PullRequestObservation, error) {
	return []delivery.PullRequestObservation{}, nil
}
func (p *Provider) ObservePullRequest(context.Context, delivery.Connection, string, int) (delivery.PullRequestObservation, error) {
	return delivery.PullRequestObservation{}, ErrUnsupported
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

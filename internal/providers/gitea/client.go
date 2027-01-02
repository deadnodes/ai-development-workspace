// Package gitea implements read-only Gitea and Forgejo API v1 observations.
package gitea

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

var _ delivery.GitHost = (*Provider)(nil)
var _ delivery.CommitStatusObserver = (*Provider)(nil)

const pageSize = 50

type cachedRepository struct {
	name  string
	until time.Time
}

type Provider struct {
	client   *http.Client
	caMu     sync.Mutex
	caClient map[string]*http.Client
	repoMu   sync.Mutex
	repos    map[string]cachedRepository
}

func New() *Provider { return NewWithClient(nil) }
func NewWithClient(h *http.Client) *Provider {
	if h == nil {
		h = &http.Client{}
	}
	c := *h
	c.Timeout = 30 * time.Second
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Provider{client: &c, caClient: map[string]*http.Client{}, repos: map[string]cachedRepository{}}
}

func title(c delivery.Connection) string {
	if c.Kind() == "forgejo" {
		return "Forgejo"
	}
	return "Gitea"
}

func readSecret(ref string) ([]byte, error) {
	if !strings.HasPrefix(ref, "file:") {
		return nil, errors.New("secret must use file:")
	}
	name := strings.TrimPrefix(ref, "file:")
	if !filepath.IsAbs(name) {
		return nil, errors.New("invalid secret reference")
	}
	root := os.Getenv("RCP_SECRET_DIR")
	if root == "" {
		root = "/run/secrets"
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, errors.New("secret directory unavailable")
	}
	name, err = filepath.Abs(name)
	if err != nil {
		return nil, errors.New("invalid secret reference")
	}
	rel, err := filepath.Rel(root, name)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("secret unavailable")
	}
	if filepath.Dir(rel) != "." {
		return nil, errors.New("secrets must be direct children of RCP_SECRET_DIR")
	}
	return secretfile.Read(rel)
}

func credential(ref string) (string, error) {
	b, err := readSecret(ref)
	v := strings.TrimSpace(string(b))
	if err != nil || len(b) > 65536 || v == "" || strings.ContainsAny(v, "\r\n") {
		return "", errors.New("credential unavailable")
	}
	return v, nil
}

func base(c delivery.Connection) (string, error) {
	u, err := url.Parse(strings.TrimRight(c.APIURL, "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid base URL")
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/") + "/api/v1", nil
}

func (p *Provider) httpClient(c delivery.Connection) (*http.Client, error) {
	if c.CARef == "" {
		return p.client, nil
	}
	pem, err := readSecret(c.CARef)
	if err != nil || len(pem) > 1<<20 {
		return nil, errors.New("CA unavailable")
	}
	digest := sha256.Sum256(pem)
	key := c.CARef + ":" + fmt.Sprintf("%x", digest[:])
	p.caMu.Lock()
	defer p.caMu.Unlock()
	if h := p.caClient[key]; h != nil {
		return h, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid CA PEM")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if configured, ok := p.client.Transport.(*http.Transport); ok {
		tr = configured.Clone()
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
	p.caClient[key] = &h
	return &h, nil
}

// request has no method argument because this client only reads provider data.
func (p *Provider) request(ctx context.Context, c delivery.Connection, endpoint string, out any) (http.Header, error) {
	path := strings.SplitN(endpoint, "?", 2)[0]
	token, err := credential(c.TokenRef)
	if err != nil {
		return nil, fmt.Errorf("%s GET %s: credential unavailable", title(c), path)
	}
	failure := func(reason string) error { return fmt.Errorf("%s GET %s: %s", title(c), path, reason) }
	b, err := base(c)
	if err != nil {
		return nil, failure("invalid base URL")
	}
	h, err := p.httpClient(c)
	if err != nil {
		return nil, failure("TLS configuration failure")
	}
	u, err := url.Parse(b + endpoint)
	if err != nil {
		return nil, failure("invalid request")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, failure("invalid request")
	}
	req.Header.Set("Authorization", "token "+token)
	req.Header.Set("Accept", "application/json")
	res, err := h.Do(req)
	if err != nil {
		reason := "connection failure"
		var networkError net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &networkError) && networkError.Timeout() {
			reason = "timeout"
		}
		return nil, failure(reason)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if err != nil {
		return nil, failure("response read failure")
	}
	if len(raw) > 4<<20 {
		return nil, failure("response too large")
	}
	if res.StatusCode == http.StatusTooManyRequests {
		return nil, &delivery.RateLimitError{RetryAfter: retryAfter(res.Header.Get("Retry-After"), time.Now()), Err: &APIError{Status: res.StatusCode, Path: path, Title: title(c)}}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, &APIError{Status: res.StatusCode, Path: path, Title: title(c)}
	}
	if bytes.Contains(raw, []byte(token)) {
		return nil, failure("invalid response")
	}
	if out != nil && json.Unmarshal(raw, out) != nil {
		return nil, failure("invalid response")
	}
	return res.Header, nil
}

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
	Status      int
	Path, Title string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s GET %s: HTTP %d", e.Title, e.Path, e.Status)
}
func (e *APIError) Is(target error) bool { return target == delivery.ErrNotFound && e.Status == 404 }

func pageEndpoint(path string, page int) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + "page=" + strconv.Itoa(page) + "&limit=" + strconv.Itoa(pageSize)
}

func (p *Provider) page(ctx context.Context, c delivery.Connection, path string, number int) ([]json.RawMessage, int, bool, error) {
	var raw json.RawMessage
	header, err := p.request(ctx, c, pageEndpoint(path, number), &raw)
	if err != nil {
		return nil, 0, false, err
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '[' {
		return nil, 0, false, fmt.Errorf("%s GET %s: invalid list response", title(c), strings.SplitN(path, "?", 2)[0])
	}
	var rows []json.RawMessage
	if json.Unmarshal(raw, &rows) != nil {
		return nil, 0, false, fmt.Errorf("%s GET %s: invalid list response", title(c), strings.SplitN(path, "?", 2)[0])
	}
	total, err := strconv.Atoi(header.Get("X-Total-Count"))
	return rows, total, err == nil && total >= 0, nil
}

type pageReader func(context.Context, delivery.Connection, string, int) ([]json.RawMessage, int, bool, error)

// list returns all rows read and whether the provider proved that list complete.
func (p *Provider) list(ctx context.Context, c delivery.Connection, path string, bound int, read pageReader) ([]json.RawMessage, bool, error) {
	var all []json.RawMessage
	for page := 1; page <= bound; page++ {
		rows, total, hasTotal, err := read(ctx, c, path, page)
		if err != nil {
			return all, false, err
		}
		all = append(all, rows...)
		if listDone(len(rows), len(all), total, hasTotal) {
			return all, true, nil
		}
	}
	return all, false, nil
}

func listDone(pageRows, allRows, total int, hasTotal bool) bool {
	return pageRows == 0 || hasTotal && allRows >= total
}

func completeList(ctx context.Context, p *Provider, c delivery.Connection, path string, bound int) ([]json.RawMessage, error) {
	rows, complete, err := p.list(ctx, c, path, bound, p.page)
	if err != nil {
		return nil, err
	}
	if !complete {
		return nil, fmt.Errorf("%s GET %s: pagination exceeded %d pages", title(c), strings.SplitN(path, "?", 2)[0], bound)
	}
	return rows, nil
}

func decodeRows[T any](c delivery.Connection, path string, rows []json.RawMessage, valid func(T) bool) ([]T, error) {
	out := make([]T, 0, len(rows))
	for _, row := range rows {
		var v T
		if len(row) == 0 || row[0] != '{' || json.Unmarshal(row, &v) != nil || !valid(v) {
			return nil, fmt.Errorf("%s GET %s: invalid list row", title(c), strings.SplitN(path, "?", 2)[0])
		}
		out = append(out, v)
	}
	return out, nil
}

func (p *Provider) TestConnection(ctx context.Context, c delivery.Connection) error {
	var user any
	_, err := p.request(ctx, c, "/user", &user)
	return err
}

type repositoryAPI struct {
	ID       int64  `json:"id"`
	Name     string `json:"full_name"`
	Default  string `json:"default_branch"`
	CloneURL string `json:"clone_url"`
	Private  bool   `json:"private"`
}

func (p *Provider) DiscoverRepositories(ctx context.Context, c delivery.Connection) ([]delivery.RepositoryInfo, error) {
	const path = "/user/repos"
	rows, err := completeList(ctx, p, c, path, 100)
	if err != nil {
		return nil, err
	}
	vs, err := decodeRows(c, path, rows, func(v repositoryAPI) bool { return v.ID > 0 && v.Name != "" })
	if err != nil {
		return nil, err
	}
	out := make([]delivery.RepositoryInfo, 0, len(vs))
	for _, v := range vs {
		out = append(out, delivery.RepositoryInfo{ID: v.ID, FullName: v.Name, DefaultBranch: v.Default, URL: v.CloneURL, Private: v.Private})
	}
	return out, nil
}

var numericID = regexp.MustCompile(`^[1-9][0-9]*$`)
var fullSHA = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

func repoParts(name string) (string, bool) {
	parts := strings.Split(name, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || parts[0] == "." || parts[1] == "." || parts[0] == ".." || parts[1] == ".." {
		return "", false
	}
	return url.PathEscape(parts[0]) + "/" + url.PathEscape(parts[1]), true
}

func (p *Provider) repository(ctx context.Context, c delivery.Connection, locator string) (string, error) {
	if numericID.MatchString(locator) {
		id, err := strconv.ParseInt(locator, 10, 64)
		if err != nil {
			return "", fmt.Errorf("%s repository locator invalid", title(c))
		}
		key := c.APIURL + "\x00" + c.TokenRef + "\x00" + locator
		p.repoMu.Lock()
		cached, ok := p.repos[key]
		p.repoMu.Unlock()
		if ok && time.Now().Before(cached.until) {
			return cached.name, nil
		}
		var v struct {
			ID   int64  `json:"id"`
			Name string `json:"full_name"`
		}
		_, err = p.request(ctx, c, "/repositories/"+locator, &v)
		if err != nil {
			return "", err
		}
		name, valid := repoParts(v.Name)
		if v.ID != id || !valid {
			return "", fmt.Errorf("%s GET /repositories/%s: repository identity mismatch", title(c), locator)
		}
		p.repoMu.Lock()
		for key, value := range p.repos {
			if !time.Now().Before(value.until) {
				delete(p.repos, key)
			}
		}
		p.repos[key] = cachedRepository{name: name, until: time.Now().Add(time.Minute)}
		p.repoMu.Unlock()
		return name, nil
	}
	name, valid := repoParts(locator)
	if !valid {
		return "", fmt.Errorf("%s repository locator invalid", title(c))
	}
	return name, nil
}

type branchAPI struct {
	Name      string `json:"name"`
	Protected bool   `json:"protected"`
	Commit    struct {
		ID string `json:"id"`
	} `json:"commit"`
}

func branchInfo(v branchAPI) delivery.BranchInfo {
	return delivery.BranchInfo{Name: v.Name, SHA: v.Commit.ID, Protected: v.Protected}
}

func (p *Provider) Branches(ctx context.Context, c delivery.Connection, repo string) ([]delivery.BranchInfo, error) {
	name, err := p.repository(ctx, c, repo)
	if err != nil {
		return nil, err
	}
	path := "/repos/" + name + "/branches"
	rows, err := completeList(ctx, p, c, path, 100)
	if err != nil {
		return nil, err
	}
	vs, err := decodeRows(c, path, rows, func(v branchAPI) bool { return v.Name != "" })
	if err != nil {
		return nil, err
	}
	out := make([]delivery.BranchInfo, 0, len(vs))
	for _, v := range vs {
		out = append(out, branchInfo(v))
	}
	return out, nil
}

func (p *Provider) ObserveBranch(ctx context.Context, c delivery.Connection, repo, branch string) (delivery.BranchInfo, error) {
	name, err := p.repository(ctx, c, repo)
	if err != nil {
		return delivery.BranchInfo{}, err
	}
	var v branchAPI
	_, err = p.request(ctx, c, "/repos/"+name+"/branches/"+url.PathEscape(branch), &v)
	if err != nil {
		return delivery.BranchInfo{}, err
	}
	if v.Name != branch || !fullSHA.MatchString(v.Commit.ID) {
		return delivery.BranchInfo{}, fmt.Errorf("%s GET /repos/%s/branches: invalid branch", title(c), name)
	}
	return branchInfo(v), nil
}

type commitAPI struct {
	SHA    string `json:"sha"`
	URL    string `json:"html_url"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name string    `json:"name"`
			Date time.Time `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}

func (p *Provider) resolveRef(ctx context.Context, c delivery.Connection, repo, ref string) (string, error) {
	if fullSHA.MatchString(ref) {
		return ref, nil
	}
	branch, err := p.ObserveBranch(ctx, c, repo, ref)
	if err != nil {
		return "", err
	}
	return branch.SHA, nil
}

func (p *Provider) Compare(ctx context.Context, c delivery.Connection, repo, baseRef, headRef string) (delivery.CompareResult, error) {
	name, err := p.repository(ctx, c, repo)
	if err != nil {
		return delivery.CompareResult{}, err
	}
	baseSHA, err := p.resolveRef(ctx, c, repo, baseRef)
	if err != nil {
		return delivery.CompareResult{}, err
	}
	headSHA, err := p.resolveRef(ctx, c, repo, headRef)
	if err != nil {
		return delivery.CompareResult{}, err
	}
	out := delivery.CompareResult{BaseSHA: baseSHA, HeadSHA: headSHA, Commits: []delivery.CommitInfo{}, Status: "identical"}
	if baseSHA == headSHA {
		return out, nil
	}
	path := "/repos/" + name + "/commits?stat=false&verification=false&files=false"
	forward := path + "&sha=" + url.QueryEscape(headSHA) + "&not=" + url.QueryEscape(baseSHA)
	rows, err := completeList(ctx, p, c, forward, 100)
	if err != nil {
		return delivery.CompareResult{}, err
	}
	vs, err := decodeRows(c, path, rows, func(v commitAPI) bool { return fullSHA.MatchString(v.SHA) })
	if err != nil {
		return delivery.CompareResult{}, err
	}
	out.Ahead = len(vs)
	for i := len(vs) - 1; i >= 0; i-- {
		v := vs[i]
		if strings.EqualFold(v.SHA, baseSHA) {
			return delivery.CompareResult{}, fmt.Errorf("%s GET /repos/%s/commits: server ignored not filter", title(c), name)
		}
		out.Commits = append(out.Commits, delivery.CommitInfo{SHA: v.SHA, Message: v.Commit.Message, Author: v.Commit.Author.Name, AuthoredAt: v.Commit.Author.Date, URL: v.URL})
	}
	behind := path + "&sha=" + url.QueryEscape(baseSHA) + "&not=" + url.QueryEscape(headSHA)
	backRows, total, hasTotal, err := p.page(ctx, c, behind, 1)
	if err != nil {
		return delivery.CompareResult{}, err
	}
	back, err := decodeRows(c, path, backRows, func(v commitAPI) bool { return fullSHA.MatchString(v.SHA) })
	if err != nil {
		return delivery.CompareResult{}, err
	}
	for _, v := range back {
		if strings.EqualFold(v.SHA, headSHA) {
			return delivery.CompareResult{}, fmt.Errorf("%s GET /repos/%s/commits: server ignored not filter", title(c), name)
		}
	}
	out.Behind = len(backRows)
	out.BehindTruncated = len(backRows) > 0 && (!hasTotal || total > len(backRows))
	switch {
	case out.Ahead > 0 && out.Behind > 0:
		out.Status = "diverged"
	case out.Ahead > 0:
		out.Status = "ahead"
	case out.Behind > 0:
		out.Status = "behind"
	}
	return out, nil
}

type pullAPI struct {
	Number    int       `json:"number"`
	URL       string    `json:"html_url"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	Draft     bool      `json:"draft"`
	Merged    bool      `json:"merged"`
	Flow      int       `json:"flow"`
	MergeSHA  string    `json:"merge_commit_sha"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	MergedAt  time.Time `json:"merged_at"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	MergedBy struct {
		Login string `json:"login"`
	} `json:"merged_by"`
	Head struct {
		Ref    string `json:"ref"`
		Label  string `json:"label"`
		SHA    string `json:"sha"`
		RepoID int64  `json:"repo_id"`
	} `json:"head"`
	Base struct {
		Ref    string `json:"ref"`
		RepoID int64  `json:"repo_id"`
	} `json:"base"`
}

func pullHead(v pullAPI) string {
	if v.Head.Label != "" {
		return v.Head.Label
	}
	return v.Head.Ref
}
func pullObservation(v pullAPI) (delivery.PullRequestObservation, error) {
	if v.Number <= 0 || pullHead(v) == "" || v.Base.Ref == "" || v.Head.SHA == "" {
		return delivery.PullRequestObservation{}, errors.New("invalid pull request identity")
	}
	state := ""
	switch v.State {
	case "open":
		if v.Draft {
			state = "DRAFT"
		} else {
			state = "OPEN"
		}
	case "closed":
		if v.Merged {
			state = "MERGED"
		} else {
			state = "CLOSED"
		}
	default:
		return delivery.PullRequestObservation{}, errors.New("invalid pull request state")
	}
	mergeSHA := ""
	if state == "MERGED" {
		mergeSHA = v.MergeSHA
	}
	return delivery.PullRequestObservation{Number: v.Number, BaseRepositoryID: v.Base.RepoID, HeadRepositoryID: v.Head.RepoID, URL: v.URL, Title: v.Title, State: state, Head: pullHead(v), Base: v.Base.Ref, HeadSHA: v.Head.SHA, MergeSHA: mergeSHA, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt, MergedAt: v.MergedAt, Draft: v.Draft, Author: v.User.Login, MergedBy: v.MergedBy.Login, Description: v.Body, ApprovalState: "unknown"}, nil
}

func (p *Provider) DiscoverBranchPullRequests(ctx context.Context, c delivery.Connection, repo, branch string) ([]delivery.PullRequestObservation, error) {
	name, err := p.repository(ctx, c, repo)
	if err != nil {
		return nil, err
	}
	path := "/repos/" + name + "/pulls"
	filtered := path + "?state=all&sort=recentupdate&head=" + url.QueryEscape(branch)
	first, _, _, err := p.page(ctx, c, filtered, 1)
	if err != nil {
		return nil, err
	}
	firstPRs, err := decodeRows(c, filtered, first, func(v pullAPI) bool { return v.Number > 0 })
	if err != nil {
		return nil, err
	}
	unsupported := false
	for _, v := range firstPRs {
		if pullHead(v) != branch {
			unsupported = true
			break
		}
	}
	var rows []json.RawMessage
	complete := false
	if !unsupported {
		rows, complete, err = p.list(ctx, c, filtered, 20, p.page)
		if err != nil {
			return nil, err
		}
	}
	if !complete {
		// Older closed, never linked merge requests can be missed on servers without a head filter.
		rows, err = completeList(ctx, p, c, path+"?state=open&sort=recentupdate", 20)
		if err != nil {
			return nil, err
		}
		closed, _, _, err := p.page(ctx, c, path+"?state=closed&sort=recentupdate", 1)
		if err != nil {
			return nil, err
		}
		rows = append(rows, closed...)
	}
	vs, err := decodeRows(c, path, rows, func(v pullAPI) bool { return v.Number > 0 })
	if err != nil {
		return nil, err
	}
	seen := map[int]bool{}
	out := []delivery.PullRequestObservation{}
	for _, v := range vs {
		if seen[v.Number] {
			continue
		}
		seen[v.Number] = true
		if v.Flow == 1 || pullHead(v) != branch || v.Head.RepoID <= 0 || v.Base.RepoID <= 0 || v.Head.RepoID != v.Base.RepoID {
			continue
		}
		observation, err := pullObservation(v)
		if err != nil {
			return nil, fmt.Errorf("%s GET %s: %s", title(c), path, err)
		}
		out = append(out, observation)
	}
	return out, nil
}

func noAccess(err error) bool {
	var rate *delivery.RateLimitError
	if errors.As(err, &rate) {
		return false
	}
	var api *APIError
	return errors.As(err, &api) && (api.Status == 403 || api.Status == 404)
}

type reviewAPI struct {
	ID        int64  `json:"id"`
	State     string `json:"state"`
	Dismissed bool   `json:"dismissed"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
}

func (p *Provider) ObservePullRequest(ctx context.Context, c delivery.Connection, repo string, number int) (delivery.PullRequestObservation, error) {
	if number <= 0 {
		return delivery.PullRequestObservation{}, fmt.Errorf("%s invalid pull request number", title(c))
	}
	name, err := p.repository(ctx, c, repo)
	if err != nil {
		return delivery.PullRequestObservation{}, err
	}
	path := "/repos/" + name + "/pulls/" + strconv.Itoa(number)
	var v pullAPI
	_, err = p.request(ctx, c, path, &v)
	if err != nil {
		return delivery.PullRequestObservation{}, err
	}
	if v.Number != number {
		return delivery.PullRequestObservation{}, fmt.Errorf("%s GET %s: pull request identity mismatch", title(c), path)
	}
	out, err := pullObservation(v)
	if err != nil {
		return delivery.PullRequestObservation{}, fmt.Errorf("%s GET %s: %s", title(c), path, err)
	}
	reviewPath := path + "/reviews"
	rows, complete, err := p.list(ctx, c, reviewPath, 4, p.page)
	if err != nil && !noAccess(err) {
		return delivery.PullRequestObservation{}, err
	}
	reviews, err := decodeRows(c, reviewPath, rows, func(reviewAPI) bool { return true })
	if err != nil {
		return delivery.PullRequestObservation{}, err
	}
	latest := map[string]reviewAPI{}
	for _, review := range reviews {
		if review.ID <= 0 || review.User.Login == "" || review.State != "APPROVED" && review.State != "REQUEST_CHANGES" {
			continue
		}
		if old, ok := latest[review.User.Login]; !ok || review.ID > old.ID {
			latest[review.User.Login] = review
		}
	}
	approvers := []string{}
	for user, review := range latest {
		// A dismissed review keeps its state and still replaces an older one.
		if review.Dismissed {
			continue
		}
		if review.State == "APPROVED" {
			approvers = append(approvers, user)
		} else {
			out.ApprovalState = "not_approved"
		}
	}
	sort.Strings(approvers)
	out.ApprovalsCount = len(approvers)
	out.Approvers = approvers[:min(len(approvers), 20)]
	if !complete {
		out.ApprovalState = "unknown"
	}
	return out, nil
}

type statusAPI struct {
	ID      int64  `json:"id"`
	Context string `json:"context"`
	Status  string `json:"status"`
	URL     string `json:"target_url"`
}

func (p *Provider) statusPage(ctx context.Context, c delivery.Connection, path string, page int) ([]json.RawMessage, int, bool, error) {
	var body struct {
		Statuses json.RawMessage `json:"statuses"`
	}
	header, err := p.request(ctx, c, pageEndpoint(path, page), &body)
	if err != nil {
		return nil, 0, false, err
	}
	var rows []json.RawMessage
	if len(body.Statuses) > 0 && string(body.Statuses) != "null" && json.Unmarshal(body.Statuses, &rows) != nil {
		return nil, 0, false, fmt.Errorf("%s GET %s: invalid response", title(c), path)
	}
	total, err := strconv.Atoi(header.Get("X-Total-Count"))
	return rows, total, err == nil && total >= 0, nil
}

func statusState(v string) string {
	switch v {
	case "success":
		return "passed"
	case "failure", "error":
		return "failed"
	case "pending":
		return "pending"
	case "running":
		return "running"
	case "skipped":
		return "skipped"
	default:
		return "unknown"
	}
}
func targetURL(c delivery.Connection, raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if strings.HasPrefix(raw, "/") && !strings.HasPrefix(raw, "//") {
		base, err := url.Parse(c.APIURL)
		if err != nil {
			return ""
		}
		u = base.ResolveReference(u)
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

func (p *Provider) CommitStatus(ctx context.Context, c delivery.Connection, repo, sha string) (delivery.CommitStatusSummary, error) {
	out := delivery.CommitStatusSummary{SHA: sha, State: "unknown", Pipelines: []delivery.PipelineSummary{}, Statuses: []delivery.CommitStatusItem{}}
	if !fullSHA.MatchString(sha) {
		return out, fmt.Errorf("%s commit status requires exact SHA", title(c))
	}
	name, err := p.repository(ctx, c, repo)
	if err != nil {
		return out, err
	}
	path := "/repos/" + name + "/commits/" + url.PathEscape(sha) + "/status"
	raw, complete, err := p.list(ctx, c, path, 4, p.statusPage)
	if err != nil && !noAccess(err) {
		return out, err
	}
	if len(raw) == 0 && err != nil {
		return out, delivery.ErrNoStatusData
	}
	rows, err := decodeRows(c, path, raw, func(v statusAPI) bool { return v.Context != "" && v.ID > 0 })
	if err != nil {
		return out, err
	}
	type entry struct {
		item delivery.CommitStatusItem
		id   int64
	}
	latest := map[string]entry{}
	for _, row := range rows {
		if old, ok := latest[row.Context]; !ok || row.ID > old.id {
			latest[row.Context] = entry{delivery.CommitStatusItem{Name: row.Context, Status: statusState(row.Status), URL: targetURL(c, row.URL)}, row.ID}
		}
	}
	entries := make([]entry, 0, len(latest))
	for _, v := range latest {
		entries = append(entries, v)
	}
	sort.Slice(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		open := func(v entry) bool { return v.item.Status == "pending" || v.item.Status == "running" }
		if open(a) != open(b) {
			return open(a)
		}
		if a.item.Name != b.item.Name {
			return a.item.Name < b.item.Name
		}
		return a.id < b.id
	})
	states := make([]string, 0, len(entries))
	for _, v := range entries {
		states = append(states, v.item.Status)
		if len(out.Statuses) < 50 {
			out.Statuses = append(out.Statuses, v.item)
		}
	}
	out.State = delivery.AggregateStatus(states)
	if !complete && (out.State == "passed" || out.State == "skipped" || out.State == "canceled") {
		out.State = "unknown"
	}
	return out, nil
}

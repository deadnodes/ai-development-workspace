// Package jenkins provides a bounded read-only Jenkins API client.
package jenkins

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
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
	"unicode/utf8"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/secretfile"
)

var ErrUnsupported = errors.New("unsupported Jenkins operation")

const maxResponse = 2 << 20

var imagePattern = regexp.MustCompile(`[a-z0-9.-]+(:[0-9]+)?/[a-z0-9._/-]+(:[A-Za-z0-9._-]+)?(@sha256:[a-f0-9]{64})?`)

type Provider struct {
	client *http.Client
	mu     sync.Mutex
	caPEM  map[string]string
	caHTTP map[string]*http.Client
}

var _ delivery.Provider = (*Provider)(nil)

func New() *Provider { return NewWithClient(nil) }
func NewWithClient(c *http.Client) *Provider {
	if c == nil {
		c = &http.Client{}
	}
	cp := *c
	cp.Timeout = 20 * time.Second
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Provider{client: &cp, caPEM: map[string]string{}, caHTTP: map[string]*http.Client{}}
}
func ValidateJobPath(s string) ([]string, error) {
	parts := strings.Split(s, "/")
	if len(parts) == 0 || len(parts) > 10 {
		return nil, errors.New("invalid Jenkins job path")
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return nil, errors.New("invalid Jenkins job path")
		}
	}
	return parts, nil
}
func readSecret(ref string) ([]byte, error) {
	if !strings.HasPrefix(ref, "file:/") {
		return nil, errors.New("Jenkins secret unavailable")
	}
	root := os.Getenv("RCP_SECRET_DIR")
	if root == "" {
		root = "/run/secrets"
	}
	root, _ = filepath.Abs(root)
	name, _ := filepath.Abs(strings.TrimPrefix(ref, "file:"))
	rel, e := filepath.Rel(root, name)
	if e != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.Dir(rel) != "." {
		return nil, errors.New("Jenkins secret unavailable")
	}
	return secretfile.Read(rel)
}
func (p *Provider) httpClient(c delivery.Connection) (*http.Client, error) {
	if c.CARef == "" {
		return p.client, nil
	}
	pem, e := readSecret(c.CARef)
	if e != nil || len(pem) > 1<<20 {
		return nil, errors.New("Jenkins CA unavailable")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if cached := p.caHTTP[c.CARef]; cached != nil && p.caPEM[c.CARef] == string(pem) {
		return cached, nil
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("invalid Jenkins CA PEM")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	out := *p.client
	out.Transport = tr
	p.caPEM[c.CARef] = string(pem)
	p.caHTTP[c.CARef] = &out
	return &out, nil
}
func buildURL(base string, parts []string, query string) (string, error) {
	u, e := url.Parse(base)
	if e != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid Jenkins base URL")
	}
	p := strings.TrimRight(u.Path, "/")
	for _, x := range parts {
		p += "/job/" + x
	}
	u.Path = p + "/api/json"
	u.RawPath = ""
	u.RawQuery = query
	return u.String(), nil
}
func (p *Provider) get(ctx context.Context, c delivery.Connection, parts []string, tree string, out any) error {
	raw, e := readSecret(c.TokenRef)
	if e != nil || len(raw) > 65536 {
		return errors.New("Jenkins credential unavailable")
	}
	pair := strings.SplitN(strings.TrimSpace(string(raw)), ":", 2)
	if len(pair) != 2 || pair[0] == "" || pair[1] == "" {
		return errors.New("Jenkins credential unavailable")
	}
	target, e := buildURL(c.APIURL, parts, "tree="+url.QueryEscape(tree))
	if e != nil {
		return e
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if e != nil {
		return errors.New("Jenkins request failed")
	}
	req.SetBasicAuth(pair[0], pair[1])
	client, e := p.httpClient(c)
	if e != nil {
		return e
	}
	res, e := client.Do(req)
	if e != nil {
		return errors.New("Jenkins request failed")
	}
	defer res.Body.Close()
	b, e := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if e != nil || len(b) > maxResponse {
		return errors.New("Jenkins response too large")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Jenkins returned HTTP %d", res.StatusCode)
	}
	if e = json.Unmarshal(b, out); e != nil {
		return errors.New("invalid Jenkins response")
	}
	return nil
}

type apiBuild struct {
	Number      int     `json:"number"`
	URL         string  `json:"url"`
	Result      *string `json:"result"`
	Building    bool    `json:"building"`
	Timestamp   int64   `json:"timestamp"`
	Duration    int64   `json:"duration"`
	DisplayName string  `json:"displayName"`
	Description string  `json:"description"`
	Actions     []struct {
		Class             string `json:"_class"`
		LastBuiltRevision *struct {
			SHA    string `json:"SHA1"`
			Branch []struct {
				Name string `json:"name"`
			} `json:"branch"`
		} `json:"lastBuiltRevision"`
		Parameters []struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"parameters"`
		Causes []struct {
			UserID   string `json:"userId"`
			UserName string `json:"userName"`
		} `json:"causes"`
	} `json:"actions"`
	ChangeSets []changeSet `json:"changeSets"`
	// ChangeSet is the singular field freestyle builds export.
	ChangeSet *changeSet `json:"changeSet"`
}
type changeSet struct {
	Items []struct {
		CommitID string `json:"commitId"`
		Author   struct {
			FullName string `json:"fullName"`
		} `json:"author"`
		AuthorEmail string `json:"authorEmail"`
	} `json:"items"`
}
type jobResponse struct {
	Class string `json:"_class"`
	Jobs  []struct {
		Name  string `json:"name"`
		Class string `json:"_class"`
	} `json:"jobs"`
	Builds []apiBuild `json:"builds"`
}
type Build struct {
	Number                                                      int `json:"number"`
	URL, JobPath, Status, RawResult, SHA, Branch, Author, Image string
	Building                                                    bool
	StartedAt                                                   time.Time
	DurationSeconds                                             int64
	ContentHash                                                 string
}

func normalizeResult(result *string, building bool) string {
	if building {
		return "running"
	}
	if result == nil {
		return "pending"
	}
	switch *result {
	case "SUCCESS":
		return "success"
	case "FAILURE":
		return "failed"
	case "ABORTED":
		return "cancelled"
	case "UNSTABLE":
		return "attention"
	case "NOT_BUILT":
		return "skipped"
	}
	return "attention"
}
func capUTF8(value string, max int) string {
	if len(value) <= max {
		return value
	}
	value = value[:max]
	for !utf8.ValidString(value) {
		value = value[:len(value)-1]
	}
	return value
}

func hasTagOrDigest(ref string) bool {
	if strings.Contains(ref, "@sha256:") {
		return true
	}
	slash := strings.LastIndex(ref, "/")
	return strings.LastIndex(ref, ":") > slash
}

func parse(b apiBuild, job, parameter string) Build {
	v := Build{Number: b.Number, URL: b.URL, JobPath: job, Building: b.Building, StartedAt: time.UnixMilli(b.Timestamp).UTC(), DurationSeconds: b.Duration / 1000, Status: normalizeResult(b.Result, b.Building)}
	if b.Result != nil {
		v.RawResult = *b.Result
	}
	var first, firstBranch, matching, matchingBranch string
	changeSets := b.ChangeSets
	if b.ChangeSet != nil {
		changeSets = append(changeSets, *b.ChangeSet)
	}
	for _, a := range b.Actions {
		if a.LastBuiltRevision != nil && a.LastBuiltRevision.SHA != "" {
			rev := a.LastBuiltRevision.SHA
			branch := ""
			if len(a.LastBuiltRevision.Branch) > 0 {
				branch = a.LastBuiltRevision.Branch[0].Name
			}
			branch = strings.TrimPrefix(strings.TrimPrefix(branch, "refs/remotes/origin/"), "origin/")
			if first == "" {
				first, firstBranch = rev, branch
			}
			if branch == job && matching == "" {
				matching, matchingBranch = rev, branch
			}
		}
		for _, p := range a.Parameters {
			if parameter != "" && p.Name == parameter {
				v.Image = fmt.Sprint(p.Value)
			}
		}
		for _, c := range a.Causes {
			if v.Author == "" {
				v.Author = c.UserName
				if v.Author == "" {
					v.Author = c.UserID
				}
			}
		}
	}
	// SHA and branch always come from the same BuildData entry.
	v.SHA, v.Branch = matching, matchingBranch
	if v.SHA == "" {
		v.SHA, v.Branch = first, firstBranch
	}
	if v.SHA == "" {
		for _, cs := range changeSets {
			if len(cs.Items) > 0 {
				v.SHA = cs.Items[0].CommitID
				break
			}
		}
	}
	// Author: the changelog entry of the chosen revision; with a single checkout, its newest
	// changelog entry; otherwise the user cause found above.
	author := func(fullName, email string) string {
		if fullName != "" {
			return fullName
		}
		return email
	}
	matched := false
	for _, cs := range changeSets {
		for _, it := range cs.Items {
			if v.SHA != "" && it.CommitID == v.SHA {
				if a := author(it.Author.FullName, it.AuthorEmail); a != "" {
					v.Author, matched = a, true
				}
			}
		}
	}
	if !matched && len(changeSets) == 1 && len(changeSets[0].Items) > 0 {
		it := changeSets[0].Items[len(changeSets[0].Items)-1]
		if a := author(it.Author.FullName, it.AuthorEmail); a != "" {
			v.Author = a
		}
	}
	if v.Image == "" {
		if m := imagePattern.FindString(b.Description); m != "" && hasTagOrDigest(m) {
			v.Image = m
		}
	}
	v.Image = capUTF8(v.Image, 512)
	v.Branch = capUTF8(v.Branch, 256)
	v.Author = capUTF8(v.Author, 256)
	raw, _ := json.Marshal(v)
	h := sha256.Sum256(raw)
	v.ContentHash = hex.EncodeToString(h[:])
	return v
}
func safeBuildURL(raw, base string) string {
	v, err := url.Parse(raw)
	b, bErr := url.Parse(base)
	if err != nil || bErr != nil || v.Scheme != "https" || !strings.EqualFold(v.Host, b.Host) || v.User != nil || v.Fragment != "" {
		return ""
	}
	return v.String()
}

func (p *Provider) ReadJob(ctx context.Context, c delivery.Connection, path, parameter string) ([]Build, error) {
	parts, e := ValidateJobPath(path)
	if e != nil {
		return nil, e
	}
	var parent jobResponse
	if e = p.get(ctx, c, parts, "_class,jobs[name,_class]{0,50},builds[number,url,result,building,timestamp,duration,displayName,description,actions[_class,lastBuiltRevision[SHA1,branch[name]],parameters[name,value],causes[userId,userName,shortDescription]],changeSets[items[commitId,author[fullName],authorEmail]],changeSet[items[commitId,author[fullName],authorEmail]]]{0,20}", &parent); e != nil {
		return nil, e
	}
	targets := []struct {
		path, name string
		count      int
	}{{path, parts[len(parts)-1], 20}}
	if strings.HasSuffix(parent.Class, "OrganizationFolder") {
		return nil, errors.New("Jenkins organization folders are not supported; watch each repository's multibranch project")
	}
	branchChildren := strings.HasSuffix(parent.Class, "WorkflowMultiBranchProject")
	if branchChildren || parent.Class == "com.cloudbees.hudson.plugins.folder.Folder" {
		targets = nil
		for _, j := range parent.Jobs {
			targets = append(targets, struct {
				path, name string
				count      int
			}{strings.Trim(path+"/"+j.Name, "/"), j.Name, 5})
		}
	}
	out := []Build{}
	for _, t := range targets {
		var jr jobResponse
		if t.path == path {
			jr = parent
		} else {
			cp, err := ValidateJobPath(t.path)
			if err != nil {
				return nil, fmt.Errorf("Jenkins child job path is invalid: %w", err)
			}
			tree := fmt.Sprintf("_class,builds[number,url,result,building,timestamp,duration,displayName,description,actions[_class,lastBuiltRevision[SHA1,branch[name]],parameters[name,value],causes[userId,userName,shortDescription]],changeSets[items[commitId,author[fullName],authorEmail]],changeSet[items[commitId,author[fullName],authorEmail]]]{0,%d}", t.count)
			if e = p.get(ctx, c, cp, tree, &jr); e != nil {
				return nil, e
			}
		}
		for _, b := range jr.Builds {
			v := parse(b, t.name, parameter)
			v.URL = safeBuildURL(v.URL, c.APIURL)
			v.JobPath = t.path
			if v.Branch == "" && branchChildren {
				v.Branch = t.name
			}
			out = append(out, v)
		}
	}
	return out, nil
}
func (p *Provider) TestConnection(ctx context.Context, c delivery.Connection) error {
	var out map[string]any
	return p.get(ctx, c, nil, "mode,nodeDescription", &out)
}

func (p *Provider) DiscoverRepositories(context.Context, delivery.Connection) ([]delivery.RepositoryInfo, error) {
	return nil, ErrUnsupported
}
func (p *Provider) Branches(context.Context, delivery.Connection, string) ([]delivery.BranchInfo, error) {
	return nil, ErrUnsupported
}
func (p *Provider) Compare(context.Context, delivery.Connection, string, string, string) (delivery.CompareResult, error) {
	return delivery.CompareResult{}, ErrUnsupported
}
func (p *Provider) Dispatch(context.Context, delivery.Connection, delivery.BuildRequest) (delivery.DispatchResult, error) {
	return delivery.DispatchResult{}, ErrUnsupported
}
func (p *Provider) FindRun(context.Context, delivery.Connection, delivery.BuildRequest) (delivery.RunResult, error) {
	return delivery.RunResult{}, ErrUnsupported
}
func (p *Provider) InspectArtifact(context.Context, delivery.Connection, delivery.ArtifactRequest) (delivery.ArtifactResult, error) {
	return delivery.ArtifactResult{}, ErrUnsupported
}
func (p *Provider) ReadGitOps(context.Context, delivery.Connection, delivery.GitOpsRequest) (delivery.GitOpsSnapshot, error) {
	return delivery.GitOpsSnapshot{}, ErrUnsupported
}
func (p *Provider) ApplyGitOps(context.Context, delivery.Connection, delivery.GitOpsApply) (delivery.GitOpsResult, error) {
	return delivery.GitOpsResult{}, ErrUnsupported
}

var _ = strconv.Itoa

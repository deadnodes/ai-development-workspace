// Package jira reads issue labels from Jira without changing Jira state.
package jira

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"releasecontrol/internal/secretfile"
)

type Config struct{ Kind, BaseURL, Email, TokenRef, CARef string }
type Issue struct{ Title, Status, Category string }
type Reader interface {
	ReadIssues(context.Context, []string) (map[string]Issue, error)
}
type Client struct {
	config Config
	http   *http.Client
}

var keyPattern = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}-[1-9][0-9]{0,9}$`)

func New(c Config) (*Client, error) {
	c.BaseURL = strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	u, err := url.Parse(c.BaseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(c.BaseURL, "#") || u.Opaque != "" {
		return nil, errors.New("invalid Jira base URL")
	}
	if c.Kind != "cloud" && c.Kind != "server" {
		return nil, errors.New("invalid Jira kind")
	}
	if c.TokenRef == "" || !(strings.HasPrefix(c.TokenRef, "file:") || strings.HasPrefix(c.TokenRef, "env:")) {
		return nil, errors.New("invalid Jira token reference")
	}
	if c.CARef != "" && !strings.HasPrefix(c.CARef, "file:") {
		return nil, errors.New("invalid Jira CA reference")
	}
	if c.Kind == "cloud" && c.Email == "" {
		return nil, errors.New("Jira email required")
	}
	if c.Email != "" && !strings.HasPrefix(c.Email, "file:") && !strings.HasPrefix(c.Email, "env:") {
		if !validEmail(c.Email) {
			return nil, errors.New("invalid Jira email")
		}
	}
	h := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Client{config: c, http: h}, nil
}

func validEmail(v string) bool {
	a, err := mail.ParseAddress(v)
	return err == nil && a.Address == v && !strings.ContainsAny(v, "\r\n")
}

func (c *Client) credentials() (string, string, error) {
	b, err := secretfile.Resolve(c.config.TokenRef, "RCP_JIRA_", "JIRA_")
	if err != nil {
		return "", "", errors.New("Jira credential unavailable")
	}
	token := strings.TrimSpace(string(b))
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return "", "", errors.New("Jira credential unavailable")
	}
	email := c.config.Email
	if strings.HasPrefix(email, "file:") || strings.HasPrefix(email, "env:") {
		b, err = secretfile.Resolve(email, "RCP_JIRA_", "JIRA_")
		if err != nil {
			return "", "", errors.New("Jira credential unavailable")
		}
		email = strings.TrimSpace(string(b))
	}
	if c.config.Kind == "cloud" && !validEmail(email) {
		return "", "", errors.New("Jira credential unavailable")
	}
	return email, token, nil
}

func (c *Client) client() (*http.Client, error) {
	if c.config.CARef == "" {
		return c.http, nil
	}
	pem, err := secretfile.Resolve(c.config.CARef)
	if err != nil {
		return nil, errors.New("Jira CA unavailable")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("Jira CA unavailable")
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	h := *c.http
	h.Transport = tr
	return &h, nil
}

func (c *Client) request(ctx context.Context, method, path string, body []byte, out any) error {
	email, token, err := c.credentials()
	if err != nil {
		return err
	}
	h, err := c.client()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.config.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("Jira unexpected answer")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.config.Kind == "cloud" {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(email+":"+token)))
	} else {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := h.Do(req)
	if err != nil {
		var ne net.Error
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
			return errors.New("Jira timed out")
		}
		return errors.New("Jira not reachable")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 401:
		return errors.New("Jira refused credentials")
	case 403:
		return errors.New("Jira no access")
	case 429:
		return errors.New("Jira rate limit")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Jira HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
	if err != nil || len(raw) > 4<<20 {
		return errors.New("Jira unexpected answer")
	}
	if json.Unmarshal(raw, out) != nil {
		return errors.New("Jira unexpected answer")
	}
	return nil
}

type apiIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary string `json:"summary"`
		Status  struct {
			Name           string `json:"name"`
			StatusCategory struct {
				Key string `json:"key"`
			} `json:"statusCategory"`
		} `json:"status"`
	} `json:"fields"`
}

func requested(keys []string) (map[string]bool, error) {
	if len(keys) > 100 {
		return nil, errors.New("too many Jira keys")
	}
	out := make(map[string]bool, len(keys))
	for _, k := range keys {
		if !keyPattern.MatchString(k) {
			return nil, errors.New("invalid Jira key")
		}
		out[k] = true
	}
	return out, nil
}

func addIssues(out map[string]Issue, rows []apiIssue, want map[string]bool) {
	for _, row := range rows {
		if want[row.Key] {
			out[row.Key] = Issue{Title: row.Fields.Summary, Status: row.Fields.Status.Name, Category: row.Fields.Status.StatusCategory.Key}
		}
	}
}

func (c *Client) ReadIssues(ctx context.Context, keys []string) (map[string]Issue, error) {
	want, err := requested(keys)
	if err != nil {
		return nil, err
	}
	out := map[string]Issue{}
	if len(want) == 0 {
		return out, nil
	}
	if c.config.Kind == "cloud" {
		body, _ := json.Marshal(map[string]any{"issueIdsOrKeys": keys, "fields": []string{"summary", "status"}})
		var response struct {
			Issues []apiIssue `json:"issues"`
		}
		if err := c.request(ctx, "POST", "/rest/api/3/issue/bulkfetch", body, &response); err != nil {
			return nil, err
		}
		// Issues listed in issueErrors are left out like unknown keys: the caller
		// retries them later, and they cannot block the keys after them.
		addIssues(out, response.Issues, want)
	} else {
		quoted := make([]string, 0, len(keys))
		for _, key := range keys {
			quoted = append(quoted, `"`+key+`"`)
		}
		for start := 0; ; {
			q := url.Values{}
			q.Set("jql", "key in ("+strings.Join(quoted, ",")+")")
			q.Set("fields", "summary,status")
			q.Set("maxResults", strconv.Itoa(len(keys)))
			q.Set("startAt", strconv.Itoa(start))
			q.Set("validateQuery", "false")
			var response struct {
				Issues []apiIssue `json:"issues"`
				Total  int        `json:"total"`
			}
			if err := c.request(ctx, "GET", "/rest/api/2/search?"+q.Encode(), nil, &response); err != nil {
				return nil, err
			}
			addIssues(out, response.Issues, want)
			start += len(response.Issues)
			// There are never more issues than requested keys, whatever total says.
			if len(response.Issues) == 0 || start >= response.Total || start >= len(keys) {
				break
			}
		}
	}
	if len(out) == 0 {
		if err := c.Test(ctx); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (c *Client) Test(ctx context.Context) error {
	if c.config.Kind == "cloud" {
		var result struct {
			Permissions struct {
				Browse struct {
					HavePermission bool `json:"havePermission"`
				} `json:"BROWSE_PROJECTS"`
			} `json:"permissions"`
		}
		if err := c.request(ctx, "GET", "/rest/api/3/mypermissions?permissions=BROWSE_PROJECTS", nil, &result); err != nil {
			return err
		}
		if !result.Permissions.Browse.HavePermission {
			return errors.New("Jira no access")
		}
		return nil
	}
	var user struct {
		Name string `json:"name"`
	}
	if err := c.request(ctx, "GET", "/rest/api/2/myself", nil, &user); err != nil {
		return err
	}
	if user.Name == "" {
		return errors.New("Jira refused credentials")
	}
	return nil
}

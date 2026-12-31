package application

import (
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"releasecontrol/internal/domain"
	"strings"
	"unicode"
	"unicode/utf8"
)

var decisionMRName = regexp.MustCompile(`^[^/\s]+(?:/[^/\s]+)+[!#][1-9][0-9]*$`)

func validDecisionMR(s string) bool {
	if decisionMRName.MatchString(s) {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

func cleanDecisionPath(s string) (string, bool) {
	for strings.HasPrefix(s, "/") || strings.HasPrefix(s, "./") {
		s = strings.TrimPrefix(s, "/")
		s = strings.TrimPrefix(s, "./")
	}
	if s == "" || strings.Contains(s, "\\") || utf8.RuneCountInString(s) > 512 {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return "", false
		}
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." {
			return "", false
		}
	}
	clean := path.Clean(s)
	return clean, clean != "." && !strings.HasPrefix(clean, "../")
}

func validateDecision(v *domain.Memory) error {
	if len(v.Rejected) > 8 {
		return invalid("rejected: at most 8 options")
	}
	if utf8.RuneCountInString(v.ForcedBy) > 1000 {
		return invalid("forced_by: at most 1000 characters")
	}
	if utf8.RuneCountInString(v.DecidedBy) > 200 {
		return invalid("decided_by: at most 200 characters")
	}
	if len(v.Paths) > 20 {
		return invalid("paths: at most 20 paths")
	}
	if utf8.RuneCountInString(v.MergeRequest) > 512 {
		return invalid("merge_request: at most 512 characters")
	}
	if v.MergeRequest != "" && !validDecisionMR(v.MergeRequest) {
		return invalid("merge_request: expected group/project!12, owner/repo#12 or http(s) URL (at most 512 characters)")
	}
	for i, rejected := range v.Rejected {
		if n := utf8.RuneCountInString(rejected.Option); n < 1 || n > 200 {
			return invalid("rejected[%d].option: 1..200 characters", i)
		}
		if n := utf8.RuneCountInString(rejected.Reason); n < 1 || n > 400 {
			return invalid("rejected[%d].reason: 1..400 characters", i)
		}
	}
	seen := map[string]bool{}
	for i, p := range v.Paths {
		clean, ok := cleanDecisionPath(p)
		if !ok {
			return invalid("paths[%d]: repository path must be nonempty, at most 512 characters, without '..', controls or backslashes", i)
		}
		if seen[clean] {
			continue
		}
		seen[clean] = true
		v.Paths[len(seen)-1] = clean
	}
	v.Paths = v.Paths[:len(seen)]
	encoded, _ := json.Marshal(struct {
		Rejected                                    []domain.RejectedOption
		ForcedBy, DecidedBy, Replaces, MergeRequest string
		Paths                                       []string
	}{v.Rejected, v.ForcedBy, v.DecidedBy, v.Replaces, v.MergeRequest, v.Paths})
	if len(encoded) > 44<<10 {
		return invalid("rejected/paths: combined decision references exceed 44 KiB response budget")
	}
	return nil
}

func decisionMemory(st *domain.State, id string) *domain.Memory {
	for i := range st.Memories {
		if st.Memories[i].ID == id {
			return &st.Memories[i]
		}
	}
	return nil
}

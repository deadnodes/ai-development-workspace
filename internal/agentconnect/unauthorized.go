package agentconnect

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

// unauthorizedMessage accepts only a short, single-line server explanation.
// An empty result leaves the caller's existing error text in place.
func unauthorizedMessage(response *http.Response, profile, token string) string {
	if response == nil || response.StatusCode != http.StatusUnauthorized || response.Body == nil || response.ContentLength > 8<<10 {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 8<<10))
	response.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(data), response.Body), response.Body}
	if err != nil || len(data) == 0 || len(data) == 8<<10 && response.ContentLength != 8<<10 {
		return ""
	}
	var body struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &body) != nil || !utf8.ValidString(body.Message) {
		return ""
	}
	count := 0
	for _, r := range body.Message {
		count++
		if count > 1000 || !unicode.IsPrint(r) || r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' {
			return ""
		}
	}
	if count == 0 || token != "" && strings.Contains(body.Message, token) {
		return ""
	}
	if profile != "" && profile != "default" {
		return body.Message + " Use --profile " + profile + "."
	}
	return body.Message
}

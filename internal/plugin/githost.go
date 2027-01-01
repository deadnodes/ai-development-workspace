package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

// GitRules are the facts about a git host that core needs without a request.
type GitRules struct {
	// Repository says whether the connection may hold a repository of this name.
	Repository func(c delivery.Connection, fullName string) bool
	// WebURL is the address of a repository imported without one. discovered is
	// the address that discovery recorded, if any.
	WebURL func(c delivery.Connection, fullName, discovered string) string
}

// Invalid is the validation error of a plugin command.
func Invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrValidation, fmt.Sprintf(format, args...))
}

// Decode reads command data and refuses unknown fields.
func Decode(data map[string]any, v any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return Invalid("invalid data")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return Invalid("invalid fields: %v", err)
	}
	return nil
}

// SecretRef accepts env:NAME and file:/path references.
func SecretRef(ref string) bool {
	return (strings.HasPrefix(ref, "env:") && len(ref) > 4 && !strings.ContainsAny(ref[4:], " /\n\r\t")) || (strings.HasPrefix(ref, "file:/") && len(ref) > 6 && !strings.ContainsAny(ref, "\n\r"))
}

// HTTPSBase accepts an HTTPS address without credentials, query or fragment.
func HTTPSBase(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.RawQuery == "" && u.Fragment == ""
}

// GitHostBusy names running work that writes through connections of one kind.
// A background refresh only reads and does not hold the switch.
func GitHostBusy(kind string) func(*domain.State, string) string {
	return func(st *domain.State, productID string) string {
		for _, op := range st.Operations {
			if productID != "" && op.ProductID != productID || domain.TerminalOperation(op.Status) || strings.HasPrefix(op.Kind, "REFRESH_") {
				continue
			}
			for _, c := range op.Connections() {
				if c.Kind() == kind {
					return "operation " + op.ID
				}
			}
		}
		return ""
	}
}

package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func Invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrValidation, fmt.Sprintf(format, args...))
}

func Decode(data map[string]any, out any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return Invalid("invalid data")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		return Invalid("invalid fields: %v", err)
	}
	return nil
}

func SecretRef(ref string) bool {
	return (strings.HasPrefix(ref, "env:") && len(ref) > 4 && !strings.ContainsAny(ref[4:], " /\n\r\t")) || (strings.HasPrefix(ref, "file:/") && len(ref) > 6 && !strings.ContainsAny(ref, "\n\r"))
}

func GitClient(client delivery.GitHost) ConnectionClient {
	if client == nil {
		return nil
	}
	v := reflect.ValueOf(client)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		if v.IsNil() {
			return nil
		}
	}
	return client
}

// BusyGitHost protects frozen write operations from losing their connection.
func BusyGitHost(kind string) func(*domain.State, string) string {
	return func(st *domain.State, productID string) string {
		for _, op := range st.Operations {
			if productID != "" && op.ProductID != productID || domain.TerminalOperation(op.Status) {
				continue
			}
			switch op.Kind {
			case "REFRESH_GIT", "REFRESH_REPOSITORY_GIT", "REFRESH_RUNTIME", "DEV_CANDIDATE_BASELINE_CAPTURE", "DEV_CANDIDATE_RUNTIME_VERIFY", "DEV_RESTORATION_VERIFICATION", domain.WorkerOperationKind, domain.RegistryObserveOperationKind:
				continue
			}
			if op.Intelligence != nil || strings.HasPrefix(op.Kind, "INTELLIGENCE") {
				continue
			}
			connections := frozenConnections(op)
			if len(connections) == 0 {
				return "operation " + op.ID
			}
			for _, c := range connections {
				if c.Kind() == kind {
					return "operation " + op.ID
				}
			}
		}
		return ""
	}
}

func frozenConnections(op domain.ExternalOperation) []delivery.Connection {
	var out []delivery.Connection
	add := func(c delivery.Connection) {
		if c != (delivery.Connection{}) {
			out = append(out, c)
		}
	}
	addSnapshot := func(s domain.DeliverySnapshot) {
		add(s.SourceConnection)
		add(s.GitOpsConnection)
	}
	if op.Snapshot != nil {
		addSnapshot(*op.Snapshot)
	}
	for _, s := range op.PreparedDeployments {
		addSnapshot(s)
	}
	for _, s := range op.Sources {
		add(s.Connection)
	}
	if op.CheckPublication != nil {
		add(op.CheckPublication.Connection)
	}
	if op.DevActivation != nil {
		for _, group := range op.DevActivation.Groups {
			add(group.Connection)
		}
		for _, member := range op.DevActivation.Components {
			addSnapshot(member.Snapshot)
		}
	}
	if op.DevRestoration != nil {
		for _, effect := range op.DevRestoration.Effects {
			add(effect.Connection)
		}
	}
	if op.DevRestorationPlan != nil {
		for _, group := range op.DevRestorationPlan.Groups {
			add(group.Connection)
		}
	}
	if op.DevRestorationConfirmation != nil {
		for _, group := range op.DevRestorationConfirmation.Plan.Groups {
			add(group.Connection)
		}
	}
	return out
}

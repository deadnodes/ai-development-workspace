package plugin

import (
	"testing"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

func TestBusyGitHost(t *testing.T) {
	github := delivery.Connection{ID: "github-connection"}
	gitlab := delivery.Connection{ID: "gitlab-connection", ProviderKind: "gitlab"}
	tests := []struct {
		name    string
		ops     []domain.ExternalOperation
		kind    string
		product string
		want    string
	}{
		{name: "running deploy", kind: "github", product: "p", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "deploy", ProductID: "p"}, Kind: "DEPLOY", Status: "RUNNING", Snapshot: &domain.DeliverySnapshot{SourceConnection: github}}}, want: "operation deploy"},
		{name: "refresh does not block", kind: "github", product: "p", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "refresh", ProductID: "p"}, Kind: "REFRESH_GIT", Status: "RUNNING"}}},
		{name: "read-only check does not block", kind: "github", product: "p", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "verify", ProductID: "p"}, Kind: "DEV_CANDIDATE_RUNTIME_VERIFY", Status: "RUNNING"}}},
		{name: "other host can switch", kind: "gitlab", product: "p", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "deploy", ProductID: "p"}, Kind: "DEPLOY", Status: "RUNNING", Snapshot: &domain.DeliverySnapshot{SourceConnection: github}}}},
		{name: "queued compose has no connection", kind: "gitlab", product: "p", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "compose", ProductID: "p"}, Kind: "COMPOSE", Status: "PENDING"}}, want: "operation compose"},
		{name: "frozen source", kind: "gitlab", product: "p", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "compose", ProductID: "p"}, Kind: "COMPOSE", Status: "RUNNING", Sources: []domain.FlowSource{{Connection: gitlab}}}}, want: "operation compose"},
		{name: "other product", kind: "github", product: "other", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "deploy", ProductID: "p"}, Kind: "DEPLOY", Status: "RUNNING", Snapshot: &domain.DeliverySnapshot{SourceConnection: github}}}},
		{name: "installation sees all products", kind: "github", ops: []domain.ExternalOperation{{Meta: domain.Meta{ID: "deploy", ProductID: "p"}, Kind: "DEPLOY", Status: "RUNNING", Snapshot: &domain.DeliverySnapshot{SourceConnection: github}}}, want: "operation deploy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &domain.State{Operations: tt.ops}
			if got := BusyGitHost(tt.kind)(st, tt.product); got != tt.want {
				t.Fatalf("busy = %q, want %q", got, tt.want)
			}
		})
	}
}

type nilGitHost struct{ delivery.GitHost }

func TestTypedNilGitClient(t *testing.T) {
	var host *nilGitHost
	if GitClient(host) != nil {
		t.Fatal("typed nil client installed")
	}
}

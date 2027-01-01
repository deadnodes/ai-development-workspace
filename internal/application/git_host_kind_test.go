package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/domain"
)

func TestUnknownGitHostKindDoesNotFallBack(t *testing.T) {
	s, m, f := externalFixture(t)
	connection(&m.state, "conn").Config.ProviderKind = "unknown-host"
	_, err := s.gitHost(connection(&m.state, "conn").Config)
	if err == nil || !strings.Contains(err.Error(), `unknown connection kind "unknown-host"`) || f.branchCalls != 0 {
		t.Fatalf("unknown host used default client: %v, calls=%d", err, f.branchCalls)
	}
	if err := scopedGitHost(&m.state, connection(&m.state, "conn").Config, "p"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("scoped host error: %v", err)
	}
	if _, err := s.Query(context.Background(), "test_connection", "conn"); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("connection query error: %v", err)
	}
	in := integration(&m.state, "i")
	in.Owner, in.Status = "agent/test", "working"
	in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
	if _, err := s.State(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.ScheduleGitRefresh(context.Background(), time.Now().UTC(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if f.branchCalls != 0 {
		t.Fatal("scheduler called the GitHub client")
	}
}

func TestOldGitHubConnectionRefreshKeepsEmptyKind(t *testing.T) {
	s, m, _ := externalFixture(t)
	if kind := connection(&m.state, "conn").Config.ProviderKind; kind != "" {
		t.Fatalf("GitHub kind was stored: %q", kind)
	}
	exec(t, s, domain.Command{Action: "refresh_integration_git", IntegrationID: "i"})
	tickNow(t, s, m)
	if op := m.state.Operations[0]; op.Status != "SUCCEEDED" {
		t.Fatalf("refresh: %+v", op)
	}
	if kind := connection(&m.state, "conn").Config.ProviderKind; kind != "" {
		t.Fatalf("refresh changed stored kind: %q", kind)
	}
}

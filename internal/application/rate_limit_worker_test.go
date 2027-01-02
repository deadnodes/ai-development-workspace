package application

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
)

type rateLimitDelivery struct {
	fakeDelivery
	failAt   string
	calls    map[string]int
	err      error
	refCalls int
}

func (f *rateLimitDelivery) refused(read string) error {
	f.calls[read]++
	if f.failAt == read && f.calls[read] == 1 {
		return f.err
	}
	return nil
}
func (f *rateLimitDelivery) Branches(ctx context.Context, c delivery.Connection, repo string) ([]delivery.BranchInfo, error) {
	if err := f.refused("Branches"); err != nil {
		return nil, err
	}
	return f.fakeDelivery.Branches(ctx, c, repo)
}
func (f *rateLimitDelivery) Compare(ctx context.Context, c delivery.Connection, repo, base, head string) (delivery.CompareResult, error) {
	if err := f.refused("Compare"); err != nil {
		return delivery.CompareResult{}, err
	}
	return f.fakeDelivery.Compare(ctx, c, repo, base, head)
}
func (f *rateLimitDelivery) ReadGitOps(ctx context.Context, c delivery.Connection, req delivery.GitOpsRequest) (delivery.GitOpsSnapshot, error) {
	if err := f.refused("ReadGitOps"); err != nil {
		return delivery.GitOpsSnapshot{}, err
	}
	return f.fakeDelivery.ReadGitOps(ctx, c, req)
}
func (f *rateLimitDelivery) EnsureRef(ctx context.Context, c delivery.Connection, repo, branch, sha string) (string, error) {
	if err := f.refused("EnsureRef"); err != nil {
		return "", err
	}
	f.refCalls++
	return sha, nil
}

func limitedFixture(t *testing.T, read string, err error) (*Service, *memoryStore, *rateLimitDelivery) {
	t.Helper()
	_, m, _ := externalFixture(t)
	f := &rateLimitDelivery{failAt: read, err: err, calls: map[string]int{}}
	f.fakeDelivery.extraBranches = []delivery.BranchInfo{{Name: "build.yml", SHA: shaBase}}
	return NewWithProvider(m, f), m, f
}

func assertLimitWait(t *testing.T, s *Service, m *memoryStore, phase, state, text string, wait time.Duration) {
	t.Helper()
	before := time.Now().UTC()
	worked, err := s.Tick(context.Background())
	if err != nil || !worked {
		t.Fatalf("tick worked=%v err=%v", worked, err)
	}
	op := m.state.Operations[0]
	if op.Phase != phase || op.DeploymentState != state || op.Status != "RUNNING" || op.LeaseOwner != "" || !op.LeaseUntil.IsZero() {
		t.Fatalf("wait changed operation: %+v", op)
	}
	if op.NextAttemptAt.Before(before.Add(wait)) || op.NextAttemptAt.After(time.Now().Add(wait+time.Second)) || !strings.HasPrefix(op.Detail, text+"rate refused; rate limit, next attempt at ") {
		t.Fatalf("bad wait: %+v", op)
	}
	if worked, err = s.Tick(context.Background()); err != nil || worked {
		t.Fatalf("operation claimable before retry: worked=%v err=%v", worked, err)
	}
}

func TestPreflightRateLimitWaitAndRevisionReuse(t *testing.T) {
	for _, read := range []string{"Branches", "Compare", "ReadGitOps"} {
		t.Run(read, func(t *testing.T) {
			s, m, f := limitedFixture(t, read, &delivery.RateLimitError{RetryAfter: 8 * time.Second, Err: errors.New("rate refused")})
			exec(t, s, deployCommand())
			m.state.Operations[0].Snapshot.Revision.ID = ""
			revisions := len(m.state.IntegrationRevisions)
			assertLimitWait(t, s, m, "PREFLIGHT", "", map[string]string{"Branches": "source branch observation failed: ", "Compare": "source comparison failed: ", "ReadGitOps": "GitOps preflight failed: "}[read], 8*time.Second)
			m.state.Operations[0].NextAttemptAt = time.Time{}
			tickNow(t, s, m)
			if f.calls[read] != 2 || m.state.Operations[0].Phase != "DISPATCH" || len(m.state.IntegrationRevisions) != revisions+1 || m.state.Operations[0].Snapshot.Revision.ID != m.state.IntegrationRevisions[revisions].ID {
				t.Fatalf("retry lost revision or failed: op=%+v calls=%v revisions=%d", m.state.Operations[0], f.calls, len(m.state.IntegrationRevisions))
			}
		})
	}
}

func TestPreflightRateLimitDeadlineAndOrdinaryError(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		wait time.Duration
		err  error
	}{
		{"too_long", 0, 11 * time.Minute, &delivery.RateLimitError{RetryAfter: 11 * time.Minute, Err: errors.New("rate refused")}},
		{"too_old", 9 * time.Minute, 2 * time.Minute, &delivery.RateLimitError{RetryAfter: 2 * time.Minute, Err: errors.New("rate refused")}},
		{"ordinary", 0, 0, errors.New("plain refusal")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := limitedFixture(t, "Branches", tc.err)
			exec(t, s, deployCommand())
			m.state.Operations[0].CreatedAt = time.Now().Add(-tc.age)
			tickNow(t, s, m)
			op := m.state.Operations[0]
			if op.Status != "FAILED" || op.DeploymentState != "FAILED" || !strings.Contains(op.Error, "source branch observation failed: ") {
				t.Fatalf("unexpected failure: %+v", op)
			}
			if tc.wait > 0 && !strings.Contains(op.Error, "rate limit ends at ") || tc.wait == 0 && strings.Contains(op.Error, "rate limit ends at ") {
				t.Fatal(op.Error)
			}
		})
	}
}

func TestManagedBranchRateLimitWaitAndDeadline(t *testing.T) {
	for _, action := range []string{"create_integration_branch", "protect_integration_revision"} {
		for _, read := range []string{"Branches", "EnsureRef"} {
			if action == "protect_integration_revision" && read == "Branches" {
				continue
			}
			t.Run(action+"_"+read, func(t *testing.T) {
				s, m, f := limitedFixture(t, read, &delivery.RateLimitError{RetryAfter: 5 * time.Second, Err: errors.New("rate refused")})
				in := integration(&m.state, "i")
				in.Repositories = []string{"source"}
				in.Branches = nil
				exec(t, s, domain.Command{Action: action, ID: "managed", IntegrationID: "i", Data: map[string]any{"application_id": "component", "base_commit": shaBase, "revision_id": "rev", "approve": true}})
				assertLimitWait(t, s, m, "CREATE_REF", "PENDING", "", 5*time.Second)
				m.state.Operations[0].NextAttemptAt = time.Time{}
				tickNow(t, s, m)
				if m.state.Operations[0].Status != "SUCCEEDED" || f.refCalls != 1 || f.calls[read] != 2 {
					t.Fatalf("retry failed: op=%+v calls=%v", m.state.Operations[0], f.calls)
				}
			})
		}
	}
	for _, tc := range []struct {
		age    time.Duration
		failed bool
	}{{44 * time.Minute, false}, {44*time.Minute + 59*time.Second, true}, {45 * time.Minute, true}} {
		t.Run(tc.age.String(), func(t *testing.T) {
			s, m, _ := limitedFixture(t, "EnsureRef", &delivery.RateLimitError{RetryAfter: 2 * time.Second, Err: errors.New("rate refused")})
			in := integration(&m.state, "i")
			in.Repositories = []string{"source"}
			in.Branches = nil
			exec(t, s, domain.Command{Action: "create_integration_branch", ID: "managed", IntegrationID: "i", Data: map[string]any{"application_id": "component", "base_commit": shaBase, "approve": true}})
			m.state.Operations[0].CreatedAt = time.Now().Add(-tc.age)
			tickNow(t, s, m)
			if op := m.state.Operations[0]; tc.failed && (op.Status != "FAILED" || !strings.HasPrefix(op.Error, "rate refused; rate limit ends at ")) || !tc.failed && (op.Status != "RUNNING" || op.DeploymentState != "PENDING") {
				t.Fatalf("wrong deadline result: %+v", op)
			}
		})
	}
}

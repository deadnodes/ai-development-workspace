package application

import (
	"testing"
	"time"

	"releasecontrol/internal/domain"
)

type gitPauseCase struct {
	name    string
	kind    string
	planner func(*domain.State, time.Time, time.Duration) gitRefreshPlan
}

func gitPauseCases() []gitPauseCase {
	return []gitPauseCase{
		{name: "integration", kind: "REFRESH_GIT", planner: planGitRefresh},
		{name: "repository", kind: "REFRESH_REPOSITORY_GIT", planner: planRepositoryGitRefresh},
	}
}

func (tc gitPauseCase) operation(at time.Time, status string) domain.ExternalOperation {
	return domain.ExternalOperation{
		Meta: domain.Meta{ProductID: "p", CreatedAt: at, UpdatedAt: at},
		Kind: tc.kind, IntegrationID: "i", RepositoryID: "source", Status: status,
	}
}

func (tc gitPauseCase) planned(st *domain.State, at time.Time, interval time.Duration) bool {
	return len(tc.planner(st, at, interval).operations) != 0
}

func TestGitRefreshPauseSteps(t *testing.T) {
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for interval, steps := range map[time.Duration][]time.Duration{
		2 * time.Minute:  {10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute, 320 * time.Minute, 6 * time.Hour, 6 * time.Hour},
		30 * time.Second: {150 * time.Second, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 40 * time.Minute, 80 * time.Minute, 160 * time.Minute, 320 * time.Minute, 6 * time.Hour, 6 * time.Hour},
	} {
		for _, tc := range gitPauseCases() {
			t.Run(tc.name+"/"+interval.String(), func(t *testing.T) {
				for n, step := range steps {
					st := gitSchedulerFixture(t)
					for i := 0; i <= n; i++ {
						st.Operations = append(st.Operations, tc.operation(base.Add(time.Duration(i)*time.Minute), "FAILED"))
					}
					last := st.Operations[len(st.Operations)-1].CreatedAt
					if tc.planned(&st, last.Add(step-time.Second), interval) || !tc.planned(&st, last.Add(step), interval) {
						t.Fatalf("failure %d: expected pause %v", n+1, step)
					}
				}
			})
		}
	}
}

func TestGitRefreshPauseSuccessBlockedAndCancelled(t *testing.T) {
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	interval := 2 * time.Minute
	for _, tc := range gitPauseCases() {
		t.Run(tc.name, func(t *testing.T) {
			st := gitSchedulerFixture(t)
			st.Operations = []domain.ExternalOperation{
				tc.operation(base, "FAILED"),
				tc.operation(base.Add(time.Minute), "FAILED"),
				tc.operation(base.Add(2*time.Minute), "SUCCEEDED"),
				tc.operation(base.Add(3*time.Minute), "FAILED"),
			}
			last := base.Add(3 * time.Minute)
			if tc.planned(&st, last.Add(10*time.Minute-time.Second), interval) || !tc.planned(&st, last.Add(10*time.Minute), interval) {
				t.Fatal("success did not reset failure count")
			}
			blocked := tc.operation(base.Add(4*time.Minute), "BLOCKED")
			st.Operations = append(st.Operations, blocked)
			last = blocked.CreatedAt
			if tc.planned(&st, last.Add(10*time.Minute-time.Second), interval) || !tc.planned(&st, last.Add(10*time.Minute), interval) {
				t.Fatal("stored BLOCKED should use fixed pause")
			}
			failed := tc.operation(base.Add(5*time.Minute), "FAILED")
			st.Operations = append(st.Operations, failed)
			last = failed.CreatedAt
			if tc.planned(&st, last.Add(20*time.Minute-time.Second), interval) || !tc.planned(&st, last.Add(20*time.Minute), interval) {
				t.Fatal("BLOCKED changed the failure count")
			}
			cancelled := tc.operation(base.Add(6*time.Minute), "CANCELLED")
			st.Operations = append(st.Operations, cancelled)
			last = cancelled.CreatedAt
			if tc.planned(&st, last.Add(interval-time.Second), interval) || !tc.planned(&st, last.Add(interval), interval) {
				t.Fatal("CANCELLED should use the normal interval")
			}
			st.Operations = append(st.Operations, tc.operation(base.Add(7*time.Minute), "FAILED"))
			last = base.Add(7 * time.Minute)
			if tc.planned(&st, last.Add(40*time.Minute-time.Second), interval) || !tc.planned(&st, last.Add(40*time.Minute), interval) {
				t.Fatal("CANCELLED changed the failure count")
			}
		})
	}
}

func TestGitRefreshPauseWorkerBlocked(t *testing.T) {
	interval := 2 * time.Minute
	for _, tc := range gitPauseCases() {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := externalFixture(t)
			in := integration(&m.state, "i")
			in.Owner = "agent/test"
			in.Status = "working"
			in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
			command := domain.Command{Action: "refresh_integration_git", IntegrationID: "i"}
			if tc.kind == "REFRESH_REPOSITORY_GIT" {
				command = domain.Command{Action: "refresh_repository_git", ProductID: "p", Data: map[string]any{"repository_id": "source"}}
			}
			exec(t, s, command)
			binding := repositoryBinding(&m.state, "source")
			connectionID := binding.ConnectionID
			binding.ConnectionID = "missing"
			tickNow(t, s, m)
			binding = repositoryBinding(&m.state, "source")
			binding.ConnectionID = connectionID
			blocked := m.state.Operations[0]
			if blocked.Status != "FAILED" || blocked.DeploymentState != "BLOCKED" || blocked.FinishedAt == nil {
				t.Fatalf("worker did not store BLOCKED as failed: %+v", blocked)
			}
			prior := tc.operation(blocked.CreatedAt.Add(-time.Hour), "FAILED")
			m.state.Operations = append(m.state.Operations, prior)
			last := *blocked.FinishedAt
			if tc.planned(&m.state, last.Add(10*time.Minute-time.Second), interval) || !tc.planned(&m.state, last.Add(10*time.Minute), interval) {
				t.Fatal("worker BLOCKED did not use fixed pause")
			}
			next := tc.operation(blocked.CreatedAt.Add(time.Minute), "FAILED")
			m.state.Operations = append(m.state.Operations, next)
			last = next.CreatedAt
			if tc.planned(&m.state, last.Add(20*time.Minute-time.Second), interval) || !tc.planned(&m.state, last.Add(20*time.Minute), interval) {
				t.Fatal("worker BLOCKED changed the failure count")
			}
		})
	}
}

func TestGitRefreshPauseTargetOrderAndLongInterval(t *testing.T) {
	base := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range gitPauseCases() {
		t.Run(tc.name, func(t *testing.T) {
			st := gitSchedulerFixture(t)
			other := tc.operation(base.Add(2*time.Minute), "FAILED")
			if tc.kind == "REFRESH_GIT" {
				other.IntegrationID = "other"
			} else {
				other.ProductID = "other"
			}
			rows := []domain.ExternalOperation{tc.operation(base, "FAILED"), tc.operation(base.Add(time.Minute), "SUCCEEDED"), tc.operation(base.Add(2*time.Minute), "FAILED"), other}
			for _, order := range [][]int{{0, 1, 2, 3}, {3, 2, 0, 1}, {1, 3, 0, 2}} {
				st.Operations = nil
				for _, i := range order {
					st.Operations = append(st.Operations, rows[i])
				}
				last := base.Add(2 * time.Minute)
				if tc.planned(&st, last.Add(10*time.Minute-time.Second), 2*time.Minute) || !tc.planned(&st, last.Add(10*time.Minute), 2*time.Minute) {
					t.Fatalf("mixed order or other target changed pause: %v", order)
				}
			}
			st.Operations = []domain.ExternalOperation{tc.operation(base, "FAILED")}
			if tc.planned(&st, base.Add(10*time.Hour-time.Second), 2*time.Hour) || !tc.planned(&st, base.Add(10*time.Hour), 2*time.Hour) {
				t.Fatal("long interval was cut to six hours")
			}
			st.Operations = nil
			for i := 0; i < 10000; i++ {
				st.Operations = append(st.Operations, tc.operation(base.Add(time.Duration(i)*time.Second), "FAILED"))
			}
			last := st.Operations[len(st.Operations)-1].CreatedAt
			if tc.planned(&st, last.Add(6*time.Hour-time.Second), 2*time.Minute) || !tc.planned(&st, last.Add(6*time.Hour), 2*time.Minute) {
				t.Fatal("large failure count changed capped pause")
			}
		})
	}
}

func TestGitRefreshPauseManualRefreshStartsImmediately(t *testing.T) {
	for _, tc := range gitPauseCases() {
		t.Run(tc.name, func(t *testing.T) {
			s, m, _ := externalFixture(t)
			in := integration(&m.state, "i")
			in.Owner = "agent/test"
			in.Status = "working"
			in.Branches = []domain.Branch{{RepositoryID: "source", Name: "feature/work"}}
			now := time.Now().UTC()
			for i := 0; i < 7; i++ {
				m.state.Operations = append(m.state.Operations, tc.operation(now.Add(-time.Duration(7-i)*time.Minute), "FAILED"))
			}
			if tc.planned(&m.state, now, 2*time.Minute) {
				t.Fatal("target was not in six-hour pause")
			}
			command := domain.Command{Action: "refresh_integration_git", IntegrationID: "i"}
			if tc.kind == "REFRESH_REPOSITORY_GIT" {
				command = domain.Command{Action: "refresh_repository_git", ProductID: "p", Data: map[string]any{"repository_id": "source"}}
			}
			exec(t, s, command)
			if len(m.state.Operations) != 8 || m.state.Operations[7].Status != "PENDING" || m.state.Operations[7].Kind != tc.kind {
				t.Fatalf("manual refresh was delayed: %+v", m.state.Operations)
			}
		})
	}
}

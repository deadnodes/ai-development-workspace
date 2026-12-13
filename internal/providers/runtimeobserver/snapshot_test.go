package runtimeobserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSnapshotOwnerIdentityAndPartialEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, mode, health string
		count              int
	}{
		{"owned healthy only", "", "HEALTHY", 1},
		{"terminal pods do not affect current runtime", "terminal", "HEALTHY", 1},
		{"stale generation", "stale", "NOT_READY", 1},
		{"scaled zero", "zero", "SCALED_ZERO", 0},
		{"pending pod", "pending", "NOT_READY", 1},
		{"pods forbidden", "forbidden", "UNKNOWN", 0},
		{"malformed deployment", "malformed", "UNKNOWN", 0},
		{"missing deployment", "missing", "UNKNOWN", 0},
		{"missing container", "container", "UNKNOWN", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Errorf("unexpected method %s", r.Method)
				}
				dep := `{"metadata":{"uid":"dep","generation":2},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"test"}},"template":{"spec":{"containers":[{"name":"app","image":"ghcr.io/org/app:v2"}]}}},"status":{"observedGeneration":2,"replicas":1,"updatedReplicas":1,"availableReplicas":1,"readyReplicas":1}}`
				switch {
				case strings.Contains(r.URL.Path, "deployments/"):
					switch tc.mode {
					case "missing":
						w.WriteHeader(404)
						return
					case "malformed":
						dep = `{`
					case "stale":
						dep = strings.Replace(dep, `"observedGeneration":2`, `"observedGeneration":1`, 1)
					case "zero":
						dep = strings.ReplaceAll(dep, `:1`, `:0`)
					case "container":
						dep = strings.Replace(dep, `"name":"app"`, `"name":"other"`, 1)
					}
					w.Write([]byte(dep))
				case strings.HasSuffix(r.URL.Path, "replicasets"):
					w.Write([]byte(`{"items":[{"metadata":{"uid":"rs","ownerReferences":[{"kind":"Deployment","uid":"dep","controller":true}]}},{"metadata":{"uid":"foreign-rs","ownerReferences":[{"kind":"Deployment","uid":"foreign","controller":true}]}}]}`))
				case strings.HasSuffix(r.URL.Path, "pods"):
					if tc.mode == "forbidden" {
						w.WriteHeader(403)
						return
					}
					if r.URL.Query().Get("limit") != "500" {
						t.Error("missing bounded list")
					}
					pod := func(name, owner string) map[string]any {
						phase := "Running"
						if tc.mode == "pending" {
							phase = "Pending"
						}
						return map[string]any{"metadata": map[string]any{"name": name, "uid": name, "ownerReferences": []any{map[string]any{"uid": owner, "kind": "ReplicaSet", "controller": true}}}, "spec": map[string]any{"sensitive": "do-not-store"}, "status": map[string]any{"phase": phase, "conditions": []any{map[string]string{"type": "Ready", "status": "True"}}, "containerStatuses": []any{map[string]any{"name": "app", "image": "ghcr.io/org/app:v2", "imageID": "containerd://ghcr.io/org/app@sha256:abc", "ready": true}}}}
					}
					items := []any{pod("foreign", "foreign-rs")}
					if tc.mode != "zero" {
						items = append(items, pod("ours", "rs"))
					}
					if tc.mode == "terminal" {
						for _, phase := range []string{"Succeeded", "Failed"} {
							old := pod("old-"+phase, "rs")
							old["status"].(map[string]any)["phase"] = phase
							items = append(items, old)
						}
					}
					json.NewEncoder(w).Encode(map[string]any{"items": items})
				default:
					t.Errorf("unexpected request %s", r.URL.Path)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			o := &Observer{Target: Target{ProductID: "p", EnvironmentID: "dev", ApplicationID: "app", APIURL: srv.URL, Namespace: "test", Deployment: "test", Container: "app"}, client: srv.Client()}
			got := o.Snapshot(context.Background())
			if got.Health != tc.health || len(got.Pods) != tc.count {
				t.Fatalf("snapshot %+v", got)
			}
			if tc.mode == "forbidden" && (got.WorkloadImage == "" || len(got.Errors) == 0) {
				t.Fatal("partial evidence lost")
			}
			b, _ := json.Marshal(got)
			if strings.Contains(string(b), "do-not-store") {
				t.Fatal("sensitive pod fields persisted")
			}
		})
	}
}

func TestArgoCDApplicationSnapshots(t *testing.T) {
	var body string
	statusCode := http.StatusOK
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("method %s", r.Method)
		}
		if r.URL.Path != "/apis/argoproj.io/v1alpha1/namespaces/argocd/applications/shop" {
			t.Errorf("path %s", r.URL.Path)
		}
		w.WriteHeader(statusCode)
		if statusCode == http.StatusOK {
			_, _ = w.Write([]byte(body))
		}
	}))
	defer srv.Close()
	base := func(sync, health, phase string) string {
		return fmt.Sprintf(`{"metadata":{"name":"shop","generation":7},"spec":{"source":{"repoURL":"https://user:password@example/repo","helm":{"values":"never persist this"}}},"status":{"sync":{"status":%q,"revision":"chart-1.2.3","revisions":["chart-1.2.3","oci://digest"]},"health":{"status":%q,"message":"%s"},"summary":{"images":["z:1","a:1","a:1"]},"operationState":{"phase":%q,"message":"op","startedAt":"2026-12-01T00:00:00Z","finishedAt":"2026-12-01T00:01:00Z","syncResult":{"revision":"v2"}},"reconciledAt":"2026-12-01T00:02:00Z"}}`, sync, health, strings.Repeat("h", 320), phase)
	}
	for _, tc := range []struct{ name, sync, health, phase, wantStatus, wantHealth string }{{"ready", "Synced", "Healthy", "Succeeded", "READY", "HEALTHY"}, {"out of sync", "OutOfSync", "Healthy", "Succeeded", "PENDING", "NOT_READY"}, {"progressing", "Synced", "Progressing", "Succeeded", "PENDING", "NOT_READY"}, {"running operation", "Synced", "Healthy", "Running", "PENDING", "HEALTHY"}} {
		t.Run(tc.name, func(t *testing.T) {
			statusCode = 200
			body = base(tc.sync, tc.health, tc.phase)
			o := &Observer{Target: Target{APIURL: srv.URL, ArgoCDNamespace: "argocd", ArgoCDApplication: "shop"}, client: srv.Client()}
			got := o.Snapshot(context.Background())
			if got.ArgoCD == nil || got.ArgoCD.Status != tc.wantStatus || got.Health != tc.wantHealth {
				t.Fatalf("%+v", got)
			}
			if len(got.Pods) != 0 || got.Deployment != "" {
				t.Fatalf("Argo-only performed workload observation: %+v", got)
			}
			if len(got.ArgoCD.Images) != 2 || got.ArgoCD.Images[0] != "a:1" || len(got.ArgoCD.HealthMessage) != 300 {
				t.Fatalf("bounded values: %+v", got.ArgoCD)
			}
		})
	}
	// Fifty-one unique images are capped; history keeps the twenty greatest IDs.
	images := make([]string, 51)
	hist := make([]map[string]any, 25)
	for i := range images {
		images[i] = fmt.Sprintf("image-%02d", 50-i)
	}
	for i := range hist {
		hist[i] = map[string]any{"id": i, "revision": fmt.Sprintf("rev-%d", i), "deployedAt": time.Date(2026, 12, 1, 0, 0, i, 0, time.UTC).Format(time.RFC3339)}
	}
	doc := map[string]any{"metadata": map[string]any{"name": "shop"}, "spec": map[string]any{"source": map[string]any{"repoURL": "https://secret:token@repo", "helm": map[string]any{"values": "SECRET_VALUES"}}}, "status": map[string]any{"sync": map[string]any{"status": "Synced", "revision": "chart-v1"}, "health": map[string]any{"status": "Healthy", "message": "ok"}, "summary": map[string]any{"images": images}, "history": hist}}
	b, _ := json.Marshal(doc)
	body = string(b)
	statusCode = 200
	o := &Observer{Target: Target{APIURL: srv.URL, ArgoCDNamespace: "argocd", ArgoCDApplication: "shop"}, client: srv.Client()}
	got := o.Snapshot(context.Background())
	if len(got.ArgoCD.Images) != 50 || len(got.ArgoCD.History) != 20 || got.ArgoCD.History[0].ID != 24 || got.ArgoCD.History[19].ID != 5 {
		t.Fatalf("caps: %d/%d %+v", len(got.ArgoCD.Images), len(got.ArgoCD.History), got.ArgoCD.History)
	}
	serialized, _ := json.Marshal(got)
	if strings.Contains(string(serialized), "SECRET_VALUES") || strings.Contains(string(serialized), "secret:token") || strings.Contains(string(serialized), "user:password") {
		t.Fatalf("secret-like source fields persisted: %s", serialized)
	}
	statusCode = http.StatusForbidden
	got = o.Snapshot(context.Background())
	if got.ArgoCD.Status != "UNKNOWN" || got.ArgoCD.Error == "" || got.ArgoCD.Revision != "" || len(got.Errors) == 0 {
		t.Fatalf("403 reused data or lost error: %+v", got)
	}
}

func TestArgoTargetConfigurationValidation(t *testing.T) {
	base := Target{APIURL: "https://cluster.example", ProductID: "p", EnvironmentID: "e", ApplicationID: "a"}
	checks := []struct {
		name    string
		target  Target
		wantErr bool
	}{{"argo flux conflict", Target{APIURL: base.APIURL, ProductID: "p", EnvironmentID: "e", ApplicationID: "a", ArgoCDNamespace: "argocd", ArgoCDApplication: "shop", FluxNamespace: "flux", Kustomization: "apps", Namespace: "ns", Deployment: "d", Container: "c"}, true}, {"argo half set", Target{APIURL: base.APIURL, ProductID: "p", EnvironmentID: "e", ApplicationID: "a", ArgoCDNamespace: "argocd"}, true}, {"argo only", Target{APIURL: base.APIURL, ProductID: "p", EnvironmentID: "e", ApplicationID: "a", ArgoCDNamespace: "argocd", ArgoCDApplication: "shop"}, false}, {"workload required without argo", base, true}}
	for _, tc := range checks {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(tc.target)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestArgoCDAddsApplicationDataToWorkloadSnapshot(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "applications/"):
			_, _ = w.Write([]byte(`{"metadata":{"name":"shop"},"status":{"sync":{"status":"Synced","revision":"chart-v1"},"health":{"status":"Healthy"}}}`))
		case strings.Contains(r.URL.Path, "deployments/"):
			_, _ = w.Write([]byte(`{"metadata":{"uid":"d","generation":1},"spec":{"replicas":1,"selector":{"matchLabels":{"app":"shop"}},"template":{"spec":{"containers":[{"name":"web","image":"registry/shop:v1"}]}}},"status":{"observedGeneration":1,"replicas":1,"updatedReplicas":1,"availableReplicas":1,"readyReplicas":1}}`))
		case strings.HasSuffix(r.URL.Path, "replicasets"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{map[string]any{"metadata": map[string]any{"uid": "rs", "ownerReferences": []any{map[string]any{"kind": "Deployment", "uid": "d", "controller": true}}}}}})
		case strings.HasSuffix(r.URL.Path, "pods"):
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	o := &Observer{Target: Target{APIURL: srv.URL, Namespace: "shop", Deployment: "shop", Container: "web", ArgoCDNamespace: "argocd", ArgoCDApplication: "shop"}, client: srv.Client()}
	got := o.Snapshot(context.Background())
	if got.ArgoCD == nil || got.ArgoCD.Revision != "chart-v1" || got.WorkloadImage != "registry/shop:v1" {
		t.Fatalf("Argo fields or workload inventory missing: %+v", got)
	}
}

func TestSnapshotFluxFailureDoesNotHideRuntime(t *testing.T) {
	// Optional Flux failure is evidence about Flux, not proof runtime is absent.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }))
	defer srv.Close()
	o := &Observer{Target: Target{APIURL: srv.URL, FluxNamespace: "flux-system", Kustomization: "apps"}, client: srv.Client()}
	r := o.Snapshot(context.Background())
	if r.Flux == nil || r.Flux.Status != "UNKNOWN" || r.Flux.Error == "" || len(r.Errors) == 0 {
		t.Fatalf("%+v", r)
	}
}

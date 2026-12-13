package main

import (
	"testing"

	"releasecontrol/internal/providers/runtimeobserver"
)

func TestLegacyRuntimeLoopExcludesArgoTargets(t *testing.T) {
	flux := &runtimeobserver.Observer{Target: runtimeobserver.Target{FluxNamespace: "flux", Kustomization: "app"}}
	argo := &runtimeobserver.Observer{Target: runtimeobserver.Target{ArgoCDNamespace: "argocd", ArgoCDApplication: "shop", Namespace: "app", Deployment: "shop", Container: "web"}}
	got := legacyRuntimeObservers([]*runtimeobserver.Observer{flux, argo})
	if len(got) != 1 || got[0] != flux {
		t.Fatalf("legacy observer loop targets = %#v; want Flux only", got)
	}
}

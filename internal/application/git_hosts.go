package application

import (
	"errors"

	"releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	"releasecontrol/internal/plugins"
)

// These rules are independent of configured clients, so all connection gates agree.
var gitHostKinds = plugin.List(plugins.Default(plugins.Config{}))

func gitConnectionKind(c delivery.Connection) (plugin.Plugin, plugin.ConnectionKind, error) {
	p, ok := gitHostKinds.ByID(c.Kind())
	if !ok {
		return plugin.Plugin{}, plugin.ConnectionKind{}, invalid("unknown connection kind %q", c.Kind())
	}
	for _, kind := range p.Connections {
		if kind.Kind == c.Kind() {
			return p, kind, nil
		}
	}
	return plugin.Plugin{}, plugin.ConnectionKind{}, invalid("unknown connection kind %q", c.Kind())
}

func scopedGitHost(st *domain.State, c delivery.Connection, productID string) error {
	p, kind, err := gitConnectionKind(c)
	if err != nil {
		return err
	}
	if kind.Git == nil {
		return nil
	}
	if !gitHostKinds.On(st, p, "") {
		return pluginOffMessage(plugin.OffText(p))
	}
	if productID != "" && !gitHostKinds.On(st, p, productID) {
		return pluginOffMessage(plugin.ProductOffText(p))
	}
	return nil
}

func (s *Service) gitHost(c delivery.Connection) (delivery.GitHost, error) {
	p, kind, found := s.pluginForConnectionKind(c.Kind())
	if !found {
		return nil, invalid("unknown connection kind %q", c.Kind())
	}
	if kind.Git == nil {
		return nil, invalid("%s connection is not a git host", p.Title)
	}
	client, ok := kind.Client.(delivery.GitHost)
	if !ok || client == nil {
		return nil, invalid("%s provider not configured", p.Title)
	}
	return client, nil
}

func gitHostPart[T any](s *Service, c delivery.Connection, ability string) (T, error) {
	var zero T
	host, err := s.gitHost(c)
	if err != nil {
		return zero, err
	}
	part, ok := host.(T)
	if !ok {
		p, _, _ := gitConnectionKind(c)
		return zero, invalid("%s connections cannot %s", p.Title, ability)
	}
	return part, nil
}

func (s *Service) deploymentHostParts(snap *domain.DeliverySnapshot) error {
	if _, err := s.gitHost(snap.SourceConnection); err != nil {
		return err
	}
	if snap.Build.Mode != "NATIVE" {
		if _, err := gitHostPart[delivery.BuildRunner](s, snap.SourceConnection, "run builds"); err != nil {
			return err
		}
	}
	if _, err := gitHostPart[delivery.GitOpsWriter](s, snap.GitOpsConnection, "write GitOps"); err != nil {
		return err
	}
	if snap.Target.GitOpsMode == "PR" {
		if _, err := gitHostPart[delivery.GitOpsPRProvider](s, snap.GitOpsConnection, "create GitOps pull requests"); err != nil {
			return err
		}
	}
	return nil
}

func refreshGitHostOff(st *domain.State, op domain.ExternalOperation) bool {
	repositories := []string{}
	if op.Kind == "REFRESH_REPOSITORY_GIT" {
		repositories = append(repositories, op.RepositoryID)
	} else if op.Kind == "REFRESH_GIT" {
		in := integration(st, op.IntegrationID)
		if in == nil {
			return false
		}
		for _, branch := range in.Branches {
			repositories = append(repositories, branch.RepositoryID)
		}
		for _, pr := range in.PullRequests {
			repositories = append(repositories, pr.RepositoryID)
		}
		for _, revision := range st.IntegrationRevisions {
			if revision.IntegrationID == in.ID {
				repositories = append(repositories, revision.RepositoryID)
			}
		}
	}
	if len(repositories) == 0 {
		return false
	}
	for _, id := range repositories {
		binding := repositoryBinding(st, id)
		if binding == nil {
			return false
		}
		if _, err := scopedConnection(st, binding.ConnectionID, binding.ProductID); !errors.Is(err, ErrPluginOff) {
			return false
		}
	}
	return true
}

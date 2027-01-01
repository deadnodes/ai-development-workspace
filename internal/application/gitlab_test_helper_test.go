package application

import (
	"releasecontrol/internal/delivery"
	"releasecontrol/internal/plugins"
	githubplugin "releasecontrol/internal/plugins/github"
)

func configureGitLabProvider(s *Service, client delivery.GitHost) {
	s.ConfigurePlugins(plugins.Config{GitLab: client})
}

func setGitHubProvider(s *Service, client delivery.Provider) {
	s.provider = client
	for i := range s.plugins {
		if s.plugins[i].ID == "github" {
			s.plugins[i] = githubplugin.New(client)
			return
		}
	}
}

// Package plugins is the compiled-in plugin table.
package plugins

import (
	"time"

	deliverycontract "releasecontrol/internal/delivery"
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
	"releasecontrol/internal/plugins/builds"
	"releasecontrol/internal/plugins/delivery"
	"releasecontrol/internal/plugins/github"
	"releasecontrol/internal/plugins/gitlab"
	"releasecontrol/internal/plugins/jenkins"
	jiraplugin "releasecontrol/internal/plugins/jira"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

type Config struct {
	GitLab              deliverycontract.GitHost
	BuildsConfigured    bool
	DeliveryConfigured  bool
	JenkinsProvider     *jenkinsprovider.Provider
	JenkinsPollInterval time.Duration
	JenkinsRetention    time.Duration
	JiraRead            jiraplugin.ReadIssues
	JiraPollInterval    time.Duration
}

func All(config Config) []plugin.Plugin {
	d := delivery.New(config.DeliveryConfigured)
	b := builds.New(config.BuildsConfigured)
	buildUse := b.InUse
	b.InUse = func(st *domain.State) bool { return buildUse(st) || d.InUse(st) }
	return append(Default(config), b, d)
}

// Default is the table of a service that has not configured the build and
// delivery switches.
func Default(config Config) []plugin.Plugin {
	return []plugin.Plugin{github.New(), gitlab.New(config.GitLab), jenkins.New(config.JenkinsProvider, config.JenkinsPollInterval, config.JenkinsRetention), jiraplugin.New(config.JiraRead, config.JiraPollInterval)}
}

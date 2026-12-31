// Package plugins is the compiled-in plugin table.
package plugins

import (
	"time"

	"releasecontrol/internal/plugin"
	"releasecontrol/internal/plugins/jenkins"
	jenkinsprovider "releasecontrol/internal/providers/jenkins"
)

type Config struct {
	JenkinsProvider     *jenkinsprovider.Provider
	JenkinsPollInterval time.Duration
	JenkinsRetention    time.Duration
}

func All(config Config) []plugin.Plugin {
	return []plugin.Plugin{jenkins.New(config.JenkinsProvider, config.JenkinsPollInterval, config.JenkinsRetention)}
}

package transport

import (
	"releasecontrol/internal/domain"
	"releasecontrol/internal/plugin"
)

// StatusSchema publishes the domain lifecycle without transport-specific rules.
func StatusSchema() map[string]any {
	return map[string]any{"catalog": domain.StatusCatalog(), "transitions": domain.StatusTransitions(), "repository_roles": domain.RepositoryRoles(), "component_kinds": domain.ComponentKinds(), "publication_formats": domain.PublicationFormats()}
}

func StatusSchemaWith(active, all []plugin.Plugin) map[string]any {
	schema := StatusSchema()
	catalog := schema["catalog"].(map[string][]string)
	transitions := schema["transitions"].(map[string]map[string][]string)
	for _, p := range all {
		if pluginActive(active, p.ID) {
			continue
		}
		for _, name := range p.Owns.Statuses {
			delete(catalog, name)
			delete(transitions, name)
		}
	}
	if _, owned := pluginOwned(all, "status", "build"); owned && !pluginActive(active, "builds") {
		delete(schema, "publication_formats")
	}
	return schema
}

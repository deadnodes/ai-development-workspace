package domain

// PluginChoice records an explicit installation or Product switch position.
// An empty ProductID identifies the installation choice.
type PluginChoice struct {
	Meta
	PluginID string `json:"plugin_id"`
	Enabled  bool   `json:"enabled"`
}

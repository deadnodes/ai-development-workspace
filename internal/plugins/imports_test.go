package plugins

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Plugins may depend on the shared contract and domain, never on application
// or another concrete plugin.
func TestPluginPackagesDoNotImportApplicationOrEachOther(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || filepath.Ext(path) != ".go" {
			return walkErr
		}
		if !strings.Contains(filepath.ToSlash(path), "/") {
			return nil // the table imports concrete plugins by design
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		owner := strings.Split(filepath.ToSlash(path), "/")[0]
		for _, item := range file.Imports {
			name, err := strconv.Unquote(item.Path.Value)
			if err != nil {
				return err
			}
			if name == "releasecontrol/internal/application" || strings.HasPrefix(name, "releasecontrol/internal/application/") {
				t.Errorf("%s imports application", path)
			}
			if strings.HasPrefix(name, "releasecontrol/internal/plugins/") && strings.TrimPrefix(name, "releasecontrol/internal/plugins/") != owner {
				t.Errorf("%s imports another concrete plugin: %s", path, name)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

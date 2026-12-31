package secretfile

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Resolve reads a bounded secret at use time. Environment references require an
// explicitly allowed prefix; file references must be direct secret-dir children.
func Resolve(ref string, envPrefixes ...string) ([]byte, error) {
	bad := errors.New("credential unavailable")
	if strings.HasPrefix(ref, "env:") {
		name := strings.TrimPrefix(ref, "env:")
		allowed := false
		for _, prefix := range envPrefixes {
			if strings.HasPrefix(name, prefix) {
				allowed = true
			}
		}
		if !allowed || name == "" || strings.ContainsAny(name, "=\x00") {
			return nil, bad
		}
		v, ok := os.LookupEnv(name)
		if !ok || len(v) > 65536 {
			return nil, bad
		}
		return []byte(v), nil
	}
	if !strings.HasPrefix(ref, "file:") {
		return nil, bad
	}
	name := strings.TrimPrefix(ref, "file:")
	if !filepath.IsAbs(name) {
		return nil, bad
	}
	root := os.Getenv("RCP_SECRET_DIR")
	if root == "" {
		root = "/run/secrets"
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, bad
	}
	name, err = filepath.Abs(name)
	if err != nil {
		return nil, bad
	}
	rel, err := filepath.Rel(root, name)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.Dir(rel) != "." {
		return nil, bad
	}
	return Read(rel)
}

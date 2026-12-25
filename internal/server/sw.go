package server

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

// assetVersionPlaceholder stands in sw.js for the cache version; the handler
// of /sw.js replaces it with assetVersion.
const assetVersionPlaceholder = "__ASSET_VERSION__"

// assetVersion returns the first 12 hex characters of a SHA-256 over every
// file of fsys (paths sorted, path and content). The cache name of the service
// worker follows it, so every change of a UI file makes installed clients load
// the new files instead of keeping the old ones.
func assetVersion(fsys fs.FS) (string, error) {
	h := sha256.New()
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		// A length in front of the content keeps the path and content parts apart.
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(b))
		h.Write(b)
		return nil
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}

// serviceWorkerSource returns sw.js with the placeholder replaced by the
// version of the files in fsys. A sw.js without the placeholder is an error:
// a fixed cache name would bring the stale style sheet back.
func serviceWorkerSource(fsys fs.FS) ([]byte, error) {
	src, err := fs.ReadFile(fsys, "sw.js")
	if err != nil {
		return nil, err
	}
	if !strings.Contains(string(src), assetVersionPlaceholder) {
		return nil, errors.New("sw.js has no " + assetVersionPlaceholder + " placeholder")
	}
	v, err := assetVersion(fsys)
	if err != nil {
		return nil, err
	}
	return []byte(strings.ReplaceAll(string(src), assetVersionPlaceholder, v)), nil
}

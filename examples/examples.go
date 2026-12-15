// Package examples embeds the example actions that approk installs into an
// empty actions directory at start (see the install_examples setting). The
// files are the ones in examples/actions of the repository, so the
// repository, the documentation and the image show the same actions.
package examples

import (
	"embed"
	"io/fs"
)

//go:embed actions/*.yaml
var files embed.FS

// Actions returns the example actions: one action per *.yaml file at the
// top of the returned file system.
func Actions() fs.FS {
	sub, err := fs.Sub(files, "actions")
	if err != nil {
		panic(err) // "actions" is a fixed, valid path of the embedded directory
	}
	return sub
}

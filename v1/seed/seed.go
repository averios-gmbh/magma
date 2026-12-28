// Package seed carries the sample datasets the seed command materialises into
// a workspace, so the agent has data to practise processing with a script
// rather than through the model context.
package seed

import (
	"embed"
	"io/fs"
	"path"
)

// dataDir is the directory inside the embedded filesystem that holds the
// sample files.
const dataDir = "data"

// data is the embedded sample directory. The files live beside this package
// under data/, so the seed command works in a container without any external
// files.
//
//go:embed data
var data embed.FS

// Files returns the sample datasets keyed by their file name (for example
// "sales.csv"), each its raw bytes.
func Files() (map[string][]byte, error) {
	entries, err := fs.ReadDir(data, dataDir)
	if err != nil {
		return nil, err
	}
	out := make(map[string][]byte, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		content, err := fs.ReadFile(data, path.Join(dataDir, entry.Name()))
		if err != nil {
			return nil, err
		}
		out[entry.Name()] = content
	}
	return out, nil
}

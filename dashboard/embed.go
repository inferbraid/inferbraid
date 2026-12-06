// Package dashboard embeds the built Dashboard static assets when present.
package dashboard

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embedded embed.FS

// Assets returns the embedded Dashboard filesystem rooted at dist/ when
// index.html has been built into dashboard/dist.
func Assets() (fs.FS, bool) {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		return nil, false
	}
	info, err := fs.Stat(sub, "index.html")
	if err != nil || info.IsDir() {
		return nil, false
	}
	return sub, true
}

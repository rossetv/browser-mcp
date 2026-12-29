// Package static holds the files of the person's page.
package static

import "embed"

// Files is served under /static/, and index.html at /.
//
//go:embed index.html app.css *.js all:novnc
var Files embed.FS

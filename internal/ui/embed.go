package ui

import (
	"embed"
	"io/fs"
)

//go:embed static
var assets embed.FS

//go:embed static/index.html
var indexHTML string

func embeddedStatic() (fs.FS, error) {
	return fs.Sub(assets, "static")
}

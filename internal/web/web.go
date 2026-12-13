// Package web holds the static assets served next to the IPP endpoint: the
// printer icons (printer-icons, PWG 5100.13).
package web

import (
	"embed"
	"net/http"
	"strconv"
)

//go:generate go run gen_icons.go

//go:embed icon-48.png icon-128.png icon-512.png
var icons embed.FS

// IconSizes are the icon edge lengths in pixels, smallest first. The icon of
// size n is served at /icon-<n>.png.
var IconSizes = []int{48, 128, 512}

// IconPath returns the URL path of the icon of size n.
func IconPath(n int) string { return "/icon-" + strconv.Itoa(n) + ".png" }

// ServeIcon serves the icon at path and reports whether path names one.
func ServeIcon(w http.ResponseWriter, r *http.Request, path string) bool {
	for _, n := range IconSizes {
		if path == IconPath(n) {
			w.Header().Set("Cache-Control", "max-age=86400")
			http.ServeFileFS(w, r, icons, path[1:])
			return true
		}
	}
	return false
}

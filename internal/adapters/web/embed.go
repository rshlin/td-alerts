// Package web serves the demo page, which uses nothing but the public HTTP API.
package web

import (
	_ "embed"
	"net/http"
)

//go:embed index.html
var page []byte

// Page answers every request with the demo page.
func Page(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(page)
}

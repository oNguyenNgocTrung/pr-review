// Package prreview holds install.sh, so that pr-review update runs the very
// installer of its release. It is at the root because go:embed takes no file
// from a folder above its own.
package prreview

import _ "embed"

// Installer is the text of install.sh.
//
//go:embed install.sh
var Installer string

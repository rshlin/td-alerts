//go:build !race

// Package race tells allocation tests whether to skip: the race detector
// allocates on its own, so AllocsPerRun means nothing under it.
package race

// Enabled reports whether the race detector is compiled in.
const Enabled = false

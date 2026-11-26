//go:build race

package toy

// The race detector makes the agreement test about ten times slower.
const raceEnabled = true

// Package coverage does the bookkeeping for generated units: which t-way
// combinations of shape-feature levels they realise (tway.go) and which rule
// paths their reference witnesses exercise (rulepath.go).
//
// Coverage is always measured on realised features, read back from a unit's
// ShapeVector, and never on what the generator planned. Every generator arm
// (including naive random) is therefore measured with the same ruler.
package coverage

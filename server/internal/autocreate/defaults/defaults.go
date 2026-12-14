// Package defaults holds the default crews and bots (P1.25): a copy of
// agents/crews/defaults.yaml, built into the server.
//
// It is a copy because the server image is built from server/ alone, so
// go:embed cannot reach agents/. The autocreate package's tests fail when
// the copy differs from the file.
package defaults

import _ "embed"

// YAML is agents/crews/defaults.yaml.
//
//go:embed defaults.yaml
var YAML []byte

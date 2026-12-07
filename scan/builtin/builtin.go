// Package builtin carries the data files that ship inside the binary and are
// read by more than one package (the lexicon). The scan-config rules in
// channels.yaml stay embedded by package scan.
package builtin

import _ "embed"

// LexiconYAML is lexicon.yaml, the only place where language and framework
// vocabulary of the lexical layer is written down.
//
//go:embed lexicon.yaml
var LexiconYAML []byte

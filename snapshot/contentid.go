package snapshot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
)

// ContentIDFiles is the content identity of a snapshot (spec §3.1): sha256 over
// the canonical graph.jsonl re-encoded with Header.Seq = 0, then the domain
// manifest bytes, then the types bytes (empty when absent), separated by
// 0x1f. Two publications of the same graph share one ContentID whatever
// their Seq, commit or record order; any change to a record changes it.
//
// It is computed from exported FILES, never from a store: Encode normalizes
// record and key order and recomputes Counts, so the bytes hashed here are
// the canonical form regardless of how the input file was assembled.
// Tolerated Decode warnings (bad_json, unknown_kind, ...) drop the offending
// line exactly like every other reader does. Input without a snapshot header
// (empty, binary garbage, node lines only) is an error: it must not yield a
// valid-looking id, since ContentID is compared at a trust boundary.
//
// The 0x1f separator assumes the manifest, types and profile bytes contain no
// raw 0x1f: JSON (profile) cannot carry one unescaped and YAML practically
// never does.
//
// For a version 2 graph the profile bytes are appended after types, again
// separated by 0x1f (always present, possibly empty); version 1 graphs hash
// exactly the legacy bytes and ignore Profile.
func ContentIDFiles(f Files) (string, error) {
	id, _, err := DecodeFiles(f)
	return id, err
}

// DecodeFiles is ContentIDFiles for a caller that also needs the decoded
// graph: it returns both from a single decode. The snapshot is in canonical
// form (Encode's record order and compact embedded JSON), with the header as
// the file has it.
func DecodeFiles(f Files) (string, *Snapshot, error) {
	graph, domain, types := f.Graph, f.Domain, f.Types
	snap, _, err := Decode(bytes.NewReader(graph), DefaultLimits())
	if err != nil {
		return "", nil, fmt.Errorf("snapshot: ContentID: %w", err)
	}
	if snap == nil || snap.Header.Kind != "header" {
		return "", nil, errors.New("snapshot: ContentID: no snapshot header in graph.jsonl")
	}
	if snap.Header.Format != Format {
		return "", nil, fmt.Errorf("snapshot: ContentID: unrecognized format %q (want %q)", snap.Header.Format, Format)
	}
	header := snap.Header
	snap.Header.Seq = 0
	var canon bytes.Buffer
	if err := Encode(&canon, snap); err != nil {
		return "", nil, fmt.Errorf("snapshot: ContentID: %w", err)
	}
	h := sha256.New()
	h.Write(canon.Bytes())
	h.Write([]byte{0x1f})
	h.Write(domain)
	h.Write([]byte{0x1f})
	h.Write(types)
	if snap.Header.Version >= 2 {
		h.Write([]byte{0x1f})
		h.Write(f.Profile)
	}
	snap.Header = header
	return hex.EncodeToString(h.Sum(nil)), snap, nil
}

// ContentID is ContentIDFiles for graph, domain and types only. For a
// version 2 graph it therefore hashes an empty profile.
func ContentID(graph, domain, types []byte) (string, error) {
	return ContentIDFiles(Files{Graph: graph, Domain: domain, Types: types})
}

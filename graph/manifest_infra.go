package graph

import (
	"fmt"
	"path/filepath"

	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// EnsureManifestInfra creates (or re-asserts) the infrastructure nodes the
// manifest declares — brokers, caches, databases — with the manifest as
// their evidence. DiscoverFiles runs it on every discovery; the structural
// pass of `chronicle scan --full --structural-only` runs it too, since that
// path never discovers (the first structural scan of a repository drew an
// empty C1 for want of exactly these nodes). Idempotent.
func (g *Graph) EnsureManifestInfra(domainKey string, revisionID int64, m *manifest.Manifest) error {
	if m == nil {
		return nil
	}
	// Create infrastructure nodes from manifest. They belong to the
	// SCAN's domain — consulting m.Domains[0] used to stamp the
	// domain DISPLAY name ("Tom and Jerry") as domain_key when the
	// manifest key was absent.
	for _, infra := range m.Infrastructure {
		// SQ-Contract 3: one spelling per key. These raw store.UpsertNode
		// calls bypass ensureNodeID, so they must canonicalize here or the
		// manifest becomes a second writer with its own spelling. The
		// key's type segment and the node_type column must agree, so
		// both come from the same registryValidInfraType mapping.
		validType := registryValidInfraType(g.reg, infra.Type)
		keyEntry := infra
		keyEntry.Type = validType
		nodeKey := canonicalNodeKey(keyEntry.InfraNodeKey(domainKey))
		// Infra nodes must be born with the scan's revision on both
		// first/last-seen — left at the zero value, last_seen_revision_id
		// (0) is less than every real revision, so the FIRST
		// chronicle_stale_mark call after any scan marked every manifest
		// infra node stale forever, regardless of whether it was still
		// declared.
		if _, err := g.store.UpsertNode(store.NodeRow{
			NodeKey:  nodeKey,
			Layer:    "infra",
			NodeType: validType,
			// QualifiedName carries the RAW address/name verbatim (pre
			// dash-folding) — ownHostsForDomain reads it instead of
			// reverse-parsing NodeKey, whose name segment is
			// canonicalized (port colon -> dash, dots/case folded by
			// validate.NormalizeNodeKey) and can no longer be turned
			// back into a bare hostname for isExternalHost matching.
			QualifiedName:       infra.AddressOrName(),
			DomainKey:           domainKey,
			Name:                infra.Name,
			Status:              "active",
			FirstSeenRevisionID: revisionID,
			LastSeenRevisionID:  revisionID,
			// The raw declared type survives the lossy fold above —
			// ownHostsForDomain needs it to keep a declared third
			// party out of "our own network". See ManifestInfraMetadata.
			Metadata: ManifestInfraMetadata(infra.Type),
		}); err != nil {
			return fmt.Errorf("upsert infra node %s: %w", nodeKey, err)
		}
		if err := g.addCreationEvidence(nodeKey, revisionID, infra.Name,
			filepath.Join(paths.ConfiguredDir(), "chronicle.domain.yaml"), "chronicle:manifest", "manifest_key"); err != nil {
			return err
		}
	}
	return nil
}

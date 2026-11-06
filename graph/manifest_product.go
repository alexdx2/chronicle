package graph

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/alexdx2/chronicle-core/manifest"
	"github.com/alexdx2/chronicle-core/paths"
	"github.com/alexdx2/chronicle-core/store"
)

// ProductNodeKey is the canonical key of a domain's declared product node.
func ProductNodeKey(domainKey, productKey string) string {
	return canonicalNodeKey("ui:product:" + domainKey + ":" + manifest.NormalizeProductKey(productKey))
}

// ActorNodeKey is the canonical key of a declared actor node.
func ActorNodeKey(domainKey, actorKey string) string {
	return canonicalNodeKey("ui:actor:" + domainKey + ":" + manifest.NormalizeProductKey(actorKey))
}

// EnsureManifestProduct writes what the manifest declares about the product
// a domain belongs to: one product node (carrying the externals tuning as
// metadata "externals_json" for the view engine) and one node per actor.
// Returns the number of nodes written. No product declared writes nothing
// and removes nothing — a stale product node is left to stale_mark like any
// node. Idempotent; the manifest is the evidence.
func (g *Graph) EnsureManifestProduct(domainKey string, revisionID int64, m *manifest.Manifest) (int, error) {
	if m == nil {
		return 0, nil
	}
	productKey := m.ProductOf(domainKey)
	if productKey == "" {
		return 0, nil
	}
	evidencePath := filepath.Join(paths.ConfiguredDir(), "chronicle.domain.yaml")

	productName := m.Product
	for _, d := range m.Domains {
		if d.Key == domainKey && d.Product != "" {
			productName = d.Product
		}
	}
	if productName == "" {
		productName = productKey
	}
	meta := map[string]any{"declared_by": "manifest"}
	if m.Externals != nil {
		raw, err := json.Marshal(m.Externals)
		if err != nil {
			return 0, fmt.Errorf("marshal externals: %w", err)
		}
		meta["externals_json"] = string(raw)
	}
	written := 0
	write := func(nodeKey, nodeType, qualified, name string, meta map[string]any) error {
		// UpsertNode replaces metadata. The product node is shared with the
		// surface importer: carry over only the keys it owns; everything
		// else is set fresh from the manifest, so a removed declaration
		// (externals, description, a tombstone) does not linger.
		if old, err := g.store.GetNodeByKey(nodeKey); err == nil && old != nil {
			var prev map[string]any
			if json.Unmarshal([]byte(old.Metadata), &prev) == nil {
				for _, k := range []string{"address", "kind", "product"} {
					if v, ok := prev[k]; ok {
						if _, mine := meta[k]; !mine {
							meta[k] = v
						}
					}
				}
			}
		}
		md, err := json.Marshal(meta)
		if err != nil {
			return err
		}
		if _, err := g.store.UpsertNode(store.NodeRow{
			NodeKey:             nodeKey,
			Layer:               "ui",
			NodeType:            nodeType,
			QualifiedName:       qualified,
			DomainKey:           domainKey,
			Name:                name,
			Status:              "active",
			FirstSeenRevisionID: revisionID,
			LastSeenRevisionID:  revisionID,
			Metadata:            string(md),
		}); err != nil {
			return fmt.Errorf("upsert %s node %s: %w", nodeType, nodeKey, err)
		}
		written++
		return g.addCreationEvidence(nodeKey, revisionID, name, evidencePath, "chronicle:manifest", "manifest_key")
	}

	if err := write(ProductNodeKey(domainKey, productKey), "product", productKey, productName, meta); err != nil {
		return written, err
	}
	for _, a := range m.Actors {
		key := manifest.NormalizeProductKey(a.Key)
		if key == "" {
			continue
		}
		name := a.Name
		if name == "" {
			name = key
		}
		am := map[string]any{"declared_by": "manifest", "product": productKey}
		if a.Description != "" {
			am["description"] = a.Description
		}
		if err := write(ActorNodeKey(domainKey, key), "actor", key, name, am); err != nil {
			return written, err
		}
	}
	return written, nil
}

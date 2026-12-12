package manifest

import (
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/alexdx2/chronicle-core/validate"
	"gopkg.in/yaml.v3"
)

type ScanConfig struct {
	Include []string `yaml:"include,omitempty"`
	Exclude []string `yaml:"exclude,omitempty"`
	// Tests are test-code globs: in scope like Include, unless Exclude matches.
	Tests []string `yaml:"tests,omitempty"`
	// IncludeDevDeps opts this domain into manifest dependency extraction for
	// devDependencies entries (SQ-Contract 2 axis 1 section policy). Default
	// false: dev tooling deps are skipped entirely — most devDependencies are
	// build/test tooling, not architecture, and the default should hide noise
	// rather than show it.
	IncludeDevDeps bool `yaml:"include_dev_deps,omitempty"`
}

// IsTest reports whether path matches one of the Tests globs.
func (c *ScanConfig) IsTest(path string) bool {
	if c == nil {
		return false
	}
	for _, g := range c.Tests {
		if MatchGlob(path, g) {
			return true
		}
	}
	return false
}

type DomainEntry struct {
	Key         string     `yaml:"-"` // YAML map key or name (list format); used as graph domain_key
	Name        string     `yaml:"name"`
	Description string     `yaml:"description,omitempty"`
	Owner       string     `yaml:"owner,omitempty"`
	Scan        ScanConfig `yaml:"scan,omitempty"`
	// Product overrides the repo-level Manifest.Product for this domain.
	Product string `yaml:"product,omitempty"`
}

// DomainKey is the graph domain key of the entry: its key, else its name. Every place that stamps or looks up
// a domain in the graph uses this, never Name (a display name such as "okeep.auto (autocar)" is no key).
func (d DomainEntry) DomainKey() string {
	if d.Key != "" {
		return d.Key
	}
	return d.Name
}

// ActorEntry declares a human or system actor that uses the product.
type ActorEntry struct {
	Key         string `yaml:"key"`
	Name        string `yaml:"name"`
	Description string `yaml:"description,omitempty"`
}

// ExternalsEntry tunes which external dependencies are drawn as vendors.
type ExternalsEntry struct {
	Vendors          []string `yaml:"vendors,omitempty" json:"vendors,omitempty"`
	InternalSuffixes []string `yaml:"internal_suffixes,omitempty" json:"internal_suffixes,omitempty"`
}

type InfraEntry struct {
	Name        string `yaml:"name"`
	Type        string `yaml:"type"`              // broker, cache, database, queue
	Address     string `yaml:"address,omitempty"` // host:port or connection string
	Description string `yaml:"description,omitempty"`
}

// AddressOrName returns the connection address when declared, else the
// display name — the identifier InfraNodeKey folds (dashed) into its name
// segment. Exposed so writers can also stash it verbatim on a node's
// QualifiedName column: InfraNodeKey's own segment is canonicalized (port
// colon -> dash, and validate.NormalizeNodeKey further folds dots/case), so
// it can no longer be reverse-parsed back into a bare hostname the way
// graph.ownHostsForDomain needs for isExternalHost matching.
func (e InfraEntry) AddressOrName() string {
	if e.Address != "" {
		return e.Address
	}
	return e.Name
}

// InfraNodeKey returns the graph node key for this infrastructure entry.
// Format: infra:{type}:{domainKey}:{name-or-address} — the 4-segment
// layer:type:domain:qualified_name shape validate.NormalizeNodeKey requires
// (SQ-Contract 3). The previous 3-segment "infra:{type}:{address}" put the
// host in the domain slot; it never parsed, so import_all's edge validation
// could never see these nodes at all. Callers own registry validity for the
// type segment (registryValidInfraType) and must pass the SAME mapped value
// they stamp onto the node_type column, so key and column agree.
//
// A ':' inside the address or name (host:port, e.g. "kafka:9092") is
// replaced with '-' in the name segment so the port colon doesn't fold into
// the wrong segment when the key is later split on ':'.
//
// The raw string returned here is NOT guaranteed to be a fixed point of
// validate.NormalizeNodeKey — only the port-colon fold above is applied. A
// dotted address ("kafka-events.internal:9092" -> raw
// "kafka-events.internal-9092" after the port fold) still has its dot
// folded to a dash by NormalizeNodeKey's qualified-name pass, and an
// uppercase type/name is still lowercased; normalizing the raw result a
// second time changes it. Every caller MUST wrap the return value in
// graph.CanonicalNodeKey (which calls validate.NormalizeNodeKey) before
// storing or looking it up — the WRAPPED form, not this raw one, is the
// actual fixed point SQ-Contract 3 requires. All current writers
// (graph/discover.go, mcpserver's save_manifest handler) already do this.
func (e InfraEntry) InfraNodeKey(domainKey string) string {
	id := strings.ReplaceAll(e.AddressOrName(), ":", "-")
	return "infra:" + e.Type + ":" + domainKey + ":" + id
}

type ServiceEntry struct {
	Key  string `yaml:"key"`
	Path string `yaml:"path"`
	Role string `yaml:"role,omitempty"`
}

// Publishers lists the SSH public keys whose signatures make a commit on a
// chronicle/graphs/* branch a trusted graph publication (spec §4.2). The
// list is read from the DEFAULT BRANCH tip of origin, never from the
// working tree — see snapshot.LoadVerifier.
type Publishers struct {
	// AllowedSigners is in git's allowed_signers format: one
	// `<principal> [options] <keytype> <base64>` per line; options such as
	// valid-after/valid-before are passed through to git untouched. Keys
	// are never removed from this list (spec §4.2: eternal chains).
	AllowedSigners string `yaml:"allowed_signers,omitempty"`
	// Revoked is the content of a gpg.ssh.revocationFile (ssh-keygen KRL, or
	// one revoked public key per line). A revoked key is untrusted for every
	// commit regardless of time.
	Revoked string `yaml:"revoked,omitempty"`
}

type Manifest struct {
	Domains          []DomainEntry   `yaml:"-"` // custom unmarshal: supports both list and map formats
	Tech             []string        `yaml:"tech,omitempty"`
	Infrastructure   []InfraEntry    `yaml:"infrastructure,omitempty"`
	Services         []ServiceEntry  `yaml:"services,omitempty"`
	InstructionPacks []string        `yaml:"instruction_packs,omitempty"`
	Publishers       *Publishers     `yaml:"publishers,omitempty"`
	Product          string          `yaml:"product,omitempty"`
	Actors           []ActorEntry    `yaml:"actors,omitempty"`
	Externals        *ExternalsEntry `yaml:"externals,omitempty"`
}

// NormalizeProductKey folds a product key the same way domain keys are folded.
func NormalizeProductKey(s string) string {
	return validate.NormalizeName(strings.TrimSpace(s))
}

// ProductOf returns the normalized product of a domain: the domain's own
// override, else the repo-level product; "" when neither is declared.
func (m *Manifest) ProductOf(domainKey string) string {
	for _, d := range m.Domains {
		if d.Key == domainKey && d.Product != "" {
			return NormalizeProductKey(d.Product)
		}
	}
	return NormalizeProductKey(m.Product)
}

// UnmarshalYAML handles two domain formats:
// List: domains: [{name: x, scan: ...}]
// Map:  domains: {x: {name: X, scan: ...}}
func (m *Manifest) UnmarshalYAML(value *yaml.Node) error {
	// Decode into raw struct with domains as raw node
	var raw struct {
		Domains          yaml.Node       `yaml:"domains"`
		Tech             []string        `yaml:"tech,omitempty"`
		Infrastructure   []InfraEntry    `yaml:"infrastructure,omitempty"`
		Services         []ServiceEntry  `yaml:"services,omitempty"`
		InstructionPacks []string        `yaml:"instruction_packs,omitempty"`
		Publishers       *Publishers     `yaml:"publishers,omitempty"`
		Product          string          `yaml:"product,omitempty"`
		Actors           []ActorEntry    `yaml:"actors,omitempty"`
		Externals        *ExternalsEntry `yaml:"externals,omitempty"`
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}

	m.Tech = raw.Tech
	m.Infrastructure = raw.Infrastructure
	m.Services = raw.Services
	m.InstructionPacks = raw.InstructionPacks
	m.Publishers = raw.Publishers
	m.Product = raw.Product
	m.Actors = raw.Actors
	m.Externals = raw.Externals

	if raw.Domains.Kind == 0 {
		return nil // no domains field
	}

	switch raw.Domains.Kind {
	case yaml.SequenceNode:
		// List format: [{name: x, ...}]
		// an entry may state its key beside its display name: `- key: auto, name: okeep.auto (autocar)`
		var listed []struct {
			DomainEntry `yaml:",inline"`
			ListKey     string `yaml:"key"`
		}
		if err := raw.Domains.Decode(&listed); err != nil {
			return err
		}
		for _, l := range listed {
			e := l.DomainEntry
			if l.ListKey != "" {
				e.Key = l.ListKey
			}
			e.Key = e.DomainKey()
			m.Domains = append(m.Domains, e)
		}
		return nil

	case yaml.MappingNode:
		// Map format: {key: {name: X, ...}}
		// Each map entry: key is domain key, value is domain config
		type domainValue struct {
			Name             string       `yaml:"name"`
			Description      string       `yaml:"description,omitempty"`
			Owner            string       `yaml:"owner,omitempty"`
			Tech             []string     `yaml:"tech,omitempty"`
			Scan             ScanConfig   `yaml:"scan,omitempty"`
			Product          string       `yaml:"product,omitempty"`
			Infrastructure   []InfraEntry `yaml:"infrastructure,omitempty"`
			InstructionPacks []string     `yaml:"instruction_packs,omitempty"`
		}
		domainMap := map[string]domainValue{}
		if err := raw.Domains.Decode(&domainMap); err != nil {
			return fmt.Errorf("decoding domains map: %w", err)
		}
		for key, dv := range domainMap {
			name := dv.Name
			if name == "" {
				name = key
			}
			entry := DomainEntry{
				Key:         key,
				Name:        name,
				Description: dv.Description,
				Owner:       dv.Owner,
				Scan:        dv.Scan,
				Product:     dv.Product,
			}
			// Promote domain-level tech/infra/packs to manifest level if not set
			if len(dv.Tech) > 0 && len(m.Tech) == 0 {
				m.Tech = dv.Tech
			}
			if len(dv.Infrastructure) > 0 && len(m.Infrastructure) == 0 {
				m.Infrastructure = dv.Infrastructure
			}
			if len(dv.InstructionPacks) > 0 && len(m.InstructionPacks) == 0 {
				m.InstructionPacks = dv.InstructionPacks
			}
			m.Domains = append(m.Domains, entry)
		}
		return nil

	default:
		return fmt.Errorf("domains must be a list or map, got YAML kind %d", raw.Domains.Kind)
	}
}

// HasPublishers reports whether at least one real signer line is
// configured — blank lines and `#` comments do not count. Absent or
// comment-only publishers put the repository in OSS trust-all mode.
func (m *Manifest) HasPublishers() bool {
	if m == nil || m.Publishers == nil {
		return false
	}
	for _, line := range strings.Split(m.Publishers.AllowedSigners, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return true
		}
	}
	return false
}

// InferServices returns explicit services if defined, otherwise derives them
// from scan.include patterns by extracting top-level directory names.
func (m *Manifest) InferServices() []ServiceEntry {
	if len(m.Services) > 0 {
		return m.Services
	}
	seen := map[string]bool{}
	var services []ServiceEntry
	for _, d := range m.Domains {
		for _, pattern := range d.Scan.Include {
			parts := strings.SplitN(pattern, "/", 2)
			if len(parts) > 0 && parts[0] != "**" && parts[0] != "*" {
				dir := parts[0]
				if !seen[dir] {
					seen[dir] = true
					services = append(services, ServiceEntry{Key: dir, Path: dir})
				}
			}
		}
	}
	return services
}

func LoadFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading manifest: %w", err)
	}
	return Load(data)
}

func Load(data []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parsing manifest: %w", err)
	}
	if len(m.Domains) == 0 {
		return nil, fmt.Errorf("manifest validation: domains is required (must have at least one domain)")
	}
	for i, d := range m.Domains {
		if d.Name == "" {
			return nil, fmt.Errorf("manifest validation: domains[%d].name is required", i)
		}
	}
	return &m, nil
}

// DomainForFile matches a file path against each domain's scan.include/exclude patterns.
// First matching domain wins. Returns "_unassigned" if nothing matches.
func (m *Manifest) DomainForFile(filePath string) string {
	for _, d := range m.Domains {
		if domainMatchesFile(d, filePath) {
			return d.DomainKey()
		}
	}
	return "_unassigned"
}

// domainMatchesFile checks if a file matches a domain's scan config.
// If no include patterns, domain does not match any file.
// If include patterns exist, file must match at least one.
// If exclude patterns exist, file must NOT match any.
func domainMatchesFile(d DomainEntry, filePath string) bool {
	if len(d.Scan.Include) == 0 {
		return false
	}
	for _, pattern := range d.Scan.Exclude {
		if MatchGlob(filePath, pattern) {
			return false
		}
	}
	for _, pattern := range d.Scan.Include {
		if MatchGlob(filePath, pattern) {
			return true
		}
	}
	return false
}

// ReplaceDomainsWithClone replaces all domain entries with a single clone of
// baseKey re-keyed as newKey. Used by scan-lab synthetic domains so that file
// discovery assigns every file to the lab domain. Returns false if baseKey is absent.
func (m *Manifest) ReplaceDomainsWithClone(baseKey, newKey string) bool {
	for _, d := range m.Domains {
		if d.Key == baseKey {
			clone := d
			clone.Key = newKey
			m.Domains = []DomainEntry{clone}
			return true
		}
	}
	return false
}

// ScanConfigFor returns the scan config of one named domain, when declared.
// Domain-scoped discovery must not inherit other domains' includes (the
// 2026-07-18 otopoint scan pulled 820 files instead of ~350 because discover
// used the merged view for a single-domain request).
func (m *Manifest) ScanConfigFor(domainKey string) (*ScanConfig, bool) {
	for _, byKey := range []bool{true, false} {
		for i := range m.Domains {
			if byKey && m.Domains[i].DomainKey() == domainKey || !byKey && m.Domains[i].Name == domainKey {
				cfg := m.Domains[i].Scan
				return &cfg, true
			}
		}
	}
	return nil, false
}

// MergedScanConfig builds a single ScanConfig from all domains' scan patterns.
// Useful for callers that need a flat include/exclude list.
func (m *Manifest) MergedScanConfig() ScanConfig {
	var merged ScanConfig
	for _, d := range m.Domains {
		merged.Include = append(merged.Include, d.Scan.Include...)
		merged.Exclude = append(merged.Exclude, d.Scan.Exclude...)
	}
	return merged
}

// MatchGlob matches a file path against a glob pattern with segment-wise
// "**" semantics: the pattern is split on "/"; a "**" segment matches zero
// or more whole path segments — at the start, in the middle, or at the end
// of the pattern; every other segment matches exactly one path segment via
// path.Match. There is no basename fallback: a pattern with no "**" and no
// "/" (e.g. "config.json") matches only a root-level file of that exact
// name, never the same basename at any depth — any-depth intent must be
// spelled "**/config.json".
//
// The single sole exception was fixed here, not carved out: the old
// implementation split on the FIRST "**" only and matched everything after
// it against filepath.Base(filePath) — so a second "**" later in the
// pattern (e.g. "**/__tests__/**") survived as literal, un-evaluated text
// compared against a basename that can never contain "/". That made
// "**/__tests__/**" structurally incapable of ever matching anything.
func MatchGlob(filePath, pattern string) bool {
	return matchSegs(strings.Split(filePath, "/"), strings.Split(pattern, "/"))
}

// matchSegs uses the most recent globstar as a fallback. On a mismatch it
// consumes one more segment at that globstar and retries the following
// pattern, without revisiting earlier globstars.
func matchSegs(pathSegs, patSegs []string) bool {
	i, j := 0, 0
	afterStar, consumed := -1, 0
	for i < len(pathSegs) {
		if j < len(patSegs) {
			if patSegs[j] == "**" {
				for j < len(patSegs) && patSegs[j] == "**" {
					j++
				}
				afterStar, consumed = j, i
				continue
			}
			if matched, _ := path.Match(patSegs[j], pathSegs[i]); matched {
				i++
				j++
				continue
			}
		}
		if afterStar < 0 {
			return false
		}
		consumed++
		i, j = consumed, afterStar
	}
	for j < len(patSegs) && patSegs[j] == "**" {
		j++
	}
	return j == len(patSegs)
}

// DomainAliases are the display names of the manifest's domains that differ from their keys and are no other
// domain's key: names an older scan may have stamped nodes with (the graph's domain is the key).
func (m *Manifest) DomainAliases(domainKey string) []string {
	keys := map[string]bool{}
	for _, d := range m.Domains {
		keys[d.DomainKey()] = true
	}
	var out []string
	for _, d := range m.Domains {
		if d.DomainKey() == domainKey && d.Name != "" && d.Name != domainKey && !keys[d.Name] {
			out = append(out, d.Name)
		}
	}
	return out
}

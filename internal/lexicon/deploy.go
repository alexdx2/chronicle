package lexicon

import (
	"path"
	"strings"
)

// DeployEnvForms is the deploy_env_forms section: how deploy documents spell the
// environment of a unit and the addresses in it (scan/codeindex_bindings.go).
type DeployEnvForms struct {
	EnvKeys             []string          `yaml:"env_keys"`
	EntryNameKeys       []string          `yaml:"entry_name_keys"`
	EntryValueKeys      []string          `yaml:"entry_value_keys"`
	LiteralKeys         []string          `yaml:"literal_keys"`
	EnvFileKeys         []string          `yaml:"env_file_keys"`
	ConfigRefs          []string          `yaml:"config_refs"`
	TemplateKeyPrefixes []string          `yaml:"template_key_prefixes"`
	SkipDirs            []string          `yaml:"skip_dirs"`
	AddressSchemes      []string          `yaml:"address_schemes"`
	AddressVarSuffixes  []string          `yaml:"address_var_suffixes"`
	LoopbackHosts       []string          `yaml:"loopback_hosts"`
	InternalSuffixes    []string          `yaml:"internal_suffixes"`
	EnvDirs             []string          `yaml:"env_dirs"`
	EnvIgnoreWords      []string          `yaml:"env_ignore_words"`
	EnvWords            map[string]string `yaml:"env_words"`
	VarFiles            []string          `yaml:"var_files"`
	ContainerBlocks     []string          `yaml:"container_blocks"`
	ContainerEnvKeys    []string          `yaml:"container_env_keys"`
	ContainerImageKeys  []string          `yaml:"container_image_keys"`
	ResourceNameAttrs   []string          `yaml:"resource_name_attrs"`
	// An address table: a document that gives variables address values and names no unit
	// (an env file, a config-map style data block).
	TableKeys       []string `yaml:"table_keys"`
	TableKinds      []string `yaml:"table_kinds"`
	EnvFileSuffixes []string `yaml:"env_file_suffixes"`
	EnvFilePrefixes []string `yaml:"env_file_prefixes"`
	DeployDirs      []string `yaml:"deploy_dirs"`
	EnvNames        []string `yaml:"env_names"`
	// NamespaceKeys say where an object of a deployment document writes its namespace (a dotted path, first found
	// wins); a namespace that ends with an environment name states the environment of the object (W13b part 5).
	NamespaceKeys []string `yaml:"namespace_keys"`
	// TableRoleWords are the words a table (a config map) puts after the name of the unit it is the table of
	// (`wr-scheduling-config`): they say what the table is, not whose.
	TableRoleWords []string `yaml:"table_role_words"`
	// EnvAliases spell one environment of an own file's name one way (production -> prod); ExampleWords are the
	// words by which a file name says the file is an example or a template.
	EnvAliases   map[string]string `yaml:"env_aliases"`
	ExampleWords []string          `yaml:"example_words"`
	// DocumentExts are extensions of configuration documents the fallback syntax would read as source.
	DocumentExts []string `yaml:"document_exts"`

	sets map[string]map[string]bool
}

// DeployUnitKeys is the deploy_unit_keys section: where a deploy document writes the name of a unit.
type DeployUnitKeys struct {
	Image         []string `yaml:"image"`
	Build         []string `yaml:"build"`
	Names         []string `yaml:"names"`
	WorkloadKinds []string `yaml:"workload_kinds"`
	DocName       string   `yaml:"doc_name"`
	ChartFiles    []string `yaml:"chart_files"`
	// What a unit is called besides its key, and what it exposes (W13b units).
	Collections   []string `yaml:"collections"`
	ContainerName []string `yaml:"container_name"`
	Hostname      []string `yaml:"hostname"`
	NetworkKeys   []string `yaml:"network_keys"`
	AliasKeys     []string `yaml:"alias_keys"`
	PortKeys      []string `yaml:"port_keys"`
	PortValueKeys []string `yaml:"port_value_keys"`
	Containers    []string `yaml:"containers"`
	ServiceKinds  []string `yaml:"service_kinds"`
	IngressKinds  []string `yaml:"ingress_kinds"`
	SelectorKeys  []string `yaml:"selector_keys"`
	LabelKeys     []string `yaml:"label_keys"`
	HostKeys      []string `yaml:"host_keys"`
	BackendKeys   []string `yaml:"backend_keys"`

	sets map[string]map[string]bool
}

func (lx *Lexicon) initDeploy() {
	d := &lx.DeployEnvForms
	d.sets = map[string]map[string]bool{
		"env_keys": set(d.EnvKeys), "entry_name_keys": set(d.EntryNameKeys), "entry_value_keys": set(d.EntryValueKeys),
		"literal_keys": set(d.LiteralKeys), "env_file_keys": set(d.EnvFileKeys), "config_refs": set(d.ConfigRefs),
		"skip_dirs": set(d.SkipDirs), "address_schemes": set(d.AddressSchemes), "address_var_suffixes": set(d.AddressVarSuffixes),
		"loopback_hosts": set(d.LoopbackHosts), "env_dirs": set(d.EnvDirs), "env_ignore_words": set(d.EnvIgnoreWords),
		"var_files": set(d.VarFiles), "container_blocks": set(d.ContainerBlocks), "container_env_keys": set(d.ContainerEnvKeys),
		"container_image_keys": set(d.ContainerImageKeys), "resource_name_attrs": set(d.ResourceNameAttrs),
		"table_keys": set(d.TableKeys), "table_kinds": set(d.TableKinds), "deploy_dirs": set(d.DeployDirs), "env_names": set(d.EnvNames), "table_role_words": set(d.TableRoleWords), "example_words": set(d.ExampleWords), "document_exts": set(d.DocumentExts),
	}
	u := &lx.DeployUnitKeys
	u.sets = map[string]map[string]bool{
		"image": set(u.Image), "names": set(u.Names), "workload_kinds": set(u.WorkloadKinds), "chart_files": set(u.ChartFiles),
		"collections": set(u.Collections), "network_keys": set(u.NetworkKeys), "alias_keys": set(u.AliasKeys), "port_keys": set(u.PortKeys),
		"port_value_keys": set(u.PortValueKeys), "containers": set(u.Containers), "service_kinds": set(u.ServiceKinds),
		"ingress_kinds": set(u.IngressKinds), "host_keys": set(u.HostKeys),
	}
}

// DeployWord says name is a row of a list of the deploy_env_forms section.
func (lx *Lexicon) DeployWord(list, name string) bool { return lx.DeployEnvForms.sets[list][name] }

// DeployUnitWord says name is a row of a list of the deploy_unit_keys section.
func (lx *Lexicon) DeployUnitWord(list, name string) bool { return lx.DeployUnitKeys.sets[list][name] }

// TemplateKey says a top-level key is a template (a compose extension field), not a unit.
func (lx *Lexicon) TemplateKey(k string) bool {
	for _, p := range lx.DeployEnvForms.TemplateKeyPrefixes {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

// AddressVar says a variable name ends in one of the address suffixes (case-insensitive,
// after a separator or at a word start: FLEET_URL, claimsUrl, TELEMATICS_ADDR).
func (lx *Lexicon) AddressVar(name string) bool {
	low := strings.ToLower(name)
	for _, s := range lx.DeployEnvForms.AddressVarSuffixes {
		if strings.HasSuffix(low, s) {
			return true
		}
	}
	return false
}

// InternalHostSuffix returns the cluster-internal suffix a host ends in, "" for none.
func (lx *Lexicon) InternalHostSuffix(host string) string {
	low := strings.ToLower(host)
	for _, s := range lx.DeployEnvForms.InternalSuffixes {
		if strings.HasSuffix(low, s) {
			return s
		}
	}
	return ""
}

// EnvFile says a file name is an environment file (dotenv) by its suffix or prefix row.
func (lx *Lexicon) EnvFile(base string) bool {
	low := strings.ToLower(base)
	for _, s := range lx.DeployEnvForms.EnvFileSuffixes {
		if strings.HasSuffix(low, s) {
			return true
		}
	}
	for _, p := range lx.DeployEnvForms.EnvFilePrefixes {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

// ConfigDocument says a file is a document (yaml, toml, json, properties, an environment file), not source
// code: no family lists its extension and the fallback syntax does not stand for it either.
func (lx *Lexicon) ConfigDocument(p string) bool {
	if lx.DeployWord("document_exts", strings.ToLower(path.Ext(strings.ReplaceAll(p, "\\", "/")))) {
		return true
	}
	return !lx.SourceExtFile(p)
}

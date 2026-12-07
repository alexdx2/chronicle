package lexicon

import "strings"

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
	}
	u := &lx.DeployUnitKeys
	u.sets = map[string]map[string]bool{
		"image": set(u.Image), "names": set(u.Names), "workload_kinds": set(u.WorkloadKinds), "chart_files": set(u.ChartFiles),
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

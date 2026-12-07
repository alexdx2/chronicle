// Package lexicon loads and validates scan/builtin/lexicon.yaml, the data file
// that holds every language and framework word of the lexical layer
// (internal/lexis) and of the path classifiers that used to live in the
// truth oracle. Code reads rows from here; it never spells a framework.
package lexicon

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/alexdx2/chronicle-core/scan/builtin"
)

// Syntax is the comment and string syntax of one family.
type Syntax struct {
	Line           []string          `yaml:"line"`
	Block          [][2]string       `yaml:"block"`
	Nested         bool              `yaml:"nested"`
	HashNeedsSpace bool              `yaml:"hash_needs_space"`
	AttrOpener     string            `yaml:"attr_opener"` // a line opener that is not a comment when followed by [ (PHP #[Attr])
	Interp         map[string]string `yaml:"interp"`      // quote -> interpolation form
	// CommandCalls: a call may be written without parentheses (`get "/x", to: y`, `scope "/api" do`).
	CommandCalls bool `yaml:"command_calls"`
}

// Families maps files to a family name.
type Families struct {
	Ext          map[string]string `yaml:"ext"`
	Names        map[string]string `yaml:"names"`
	NamePrefixes map[string]string `yaml:"name_prefixes"`
}

// DeclKeywords are the words that open a declaration, by kind.
type DeclKeywords struct {
	Func []string `yaml:"func"`
	Type []string `yaml:"type"`
}

// TestPaths are the rules of IsTestPath.
type TestPaths struct {
	DirExact      []string `yaml:"dir_exact"`
	DirSuffix     []string `yaml:"dir_suffix"`
	DirSuffixCase []string `yaml:"dir_suffix_cased"`
	DirSuffixSep  []string `yaml:"dir_suffix_sep"`
	FileSuffix    []string `yaml:"file_suffix"`
	FileNames     []string `yaml:"file_names"`
	FilePrefixExt []struct {
		Prefix string `yaml:"prefix"`
		Ext    string `yaml:"ext"`
	} `yaml:"file_prefix_ext"`
	FileInfixExt struct {
		Infix []string `yaml:"infix"`
		Ext   []string `yaml:"ext"`
	} `yaml:"file_infix_ext"`
}

// GeneratedMarkers are the rules of IsGenerated.
type GeneratedMarkers struct {
	Path []string `yaml:"path"`
	Head []string `yaml:"head"`
}

// Values are the spellings the value resolver reads (graph/values.go).
type Values struct {
	TransparentCalls   []string `yaml:"transparent_calls"`
	TransparentMethods []string `yaml:"transparent_methods"`
	ReplaceMethods     []string `yaml:"replace_methods"`
	PathAppenders      []string `yaml:"path_appenders"`
	FormatCalls        []string `yaml:"format_calls"`
	EnvRoots           []string `yaml:"env_roots"`
	EnvCalls           []string `yaml:"env_calls"`
}

// SinkRow is one row of calls.request_sinks.
type SinkRow struct {
	Names         []string `yaml:"names"`
	Default       string   `yaml:"default"`
	GraphQL       bool     `yaml:"graphql"`
	ReceiverCtors []string `yaml:"receiver_ctors"`
}

// LinkSinks are the spellings of a URL that is a link, not a call.
type LinkSinks struct {
	Calls   []string `yaml:"calls"`
	Assigns []string `yaml:"assigns"`
}

// BaseSetters are the spellings of a client's base address.
type BaseSetters struct {
	Keys         []string `yaml:"keys"`
	CtorKeys     []string `yaml:"ctor_keys"`
	Calls        []string `yaml:"calls"`
	Constructors []string `yaml:"constructors"`
	Clients      []string `yaml:"clients"`
}

// DeclAnnot is one annotation row of calls.client_decl.
type DeclAnnot struct {
	Pattern   string   `yaml:"pattern"`
	Kind      string   `yaml:"kind"` // client | ambiguous
	Langs     []string `yaml:"langs"`
	MethodArg string   `yaml:"method_arg"`
	PathArgs  []string `yaml:"path_args"`
}

// ClientDecl are the declarative-client spellings.
type ClientDecl struct {
	Annots      []DeclAnnot `yaml:"annots"`
	Markers     []string    `yaml:"markers"`
	PrefixAnnot []string    `yaml:"prefix_annots"`
	BaseArgs    []string    `yaml:"base_args"`
	NameArgs    []string    `yaml:"name_args"`
	PathArgs    []string    `yaml:"path_args"`
	CreateCalls []string    `yaml:"create_calls"`
	ValueAnnots []string    `yaml:"value_annots"`
}

// Calls is the calls section: what sends a request, what only mentions an
// address, what gives a client its base.
type Calls struct {
	Verbs              map[string][]string `yaml:"verbs"`
	RequestSinks       []SinkRow           `yaml:"request_sinks"`
	URLKeys            []string            `yaml:"url_keys"`
	MethodKeys         []string            `yaml:"method_keys"`
	ChainURLs          []string            `yaml:"chain_urls"`
	LinkSinks          LinkSinks           `yaml:"link_sinks"`
	BaseSetters        BaseSetters         `yaml:"base_setters"`
	NonClientReceivers []string            `yaml:"non_client_receivers"`
	ClientWords        []string            `yaml:"client_words"`
	ClientDecl         ClientDecl          `yaml:"client_decl"`
}

// Lexicon is the parsed data file.
type Lexicon struct {
	Families        Families          `yaml:"families"`
	FamiliesSyntax  map[string]Syntax `yaml:"families_syntax"`
	DeclKeywords    DeclKeywords      `yaml:"decl_keywords"`
	ControlKeywords []string          `yaml:"control_keywords"`
	AssignModifiers []string          `yaml:"assign_modifiers"`
	ImportCalls     []string          `yaml:"import_calls"`
	TestPaths       TestPaths         `yaml:"test_paths"`
	Generated       GeneratedMarkers  `yaml:"generated_markers"`
	Values          Values            `yaml:"values"`
	Calls           Calls             `yaml:"calls"`
	Routes          Routes            `yaml:"routes"`
	DeployEnvForms  DeployEnvForms    `yaml:"deploy_env_forms"`
	DeployUnitKeys  DeployUnitKeys    `yaml:"deploy_unit_keys"`
	SeedSourceExts  []string          `yaml:"seed_source_exts"`

	verbOf                              map[string]string
	callSet                             map[string]map[string]bool
	funcKw, typeKw, ctlKw, modKw, impKw map[string]bool
	valSets                             map[string]map[string]bool
}

// Error carries a code so a broken lexicon is reported with a stable name.
type Error struct{ Code, Msg string }

func (e *Error) Error() string { return e.Code + ": " + e.Msg }

// Error codes.
const (
	CodeParse   = "LEXICON-PARSE"
	CodeFamily  = "LEXICON-UNKNOWN-FAMILY"
	CodeSyntax  = "LEXICON-BAD-SYNTAX"
	CodeMissing = "LEXICON-MISSING-SECTION"
)

// Parse reads and validates a lexicon document.
func Parse(b []byte) (*Lexicon, error) {
	var lx Lexicon
	if err := yaml.Unmarshal(b, &lx); err != nil {
		return nil, &Error{CodeParse, err.Error()}
	}
	if len(lx.Families.Ext) == 0 || len(lx.FamiliesSyntax) == 0 {
		return nil, &Error{CodeMissing, "families.ext and families_syntax are required"}
	}
	check := func(where, fam string) error {
		if _, ok := lx.FamiliesSyntax[fam]; !ok {
			return &Error{CodeFamily, fmt.Sprintf("%s names family %q that families_syntax does not define", where, fam)}
		}
		return nil
	}
	for e, f := range lx.Families.Ext {
		if !strings.HasPrefix(e, ".") || e != strings.ToLower(e) {
			return nil, &Error{CodeSyntax, fmt.Sprintf("extension %q must be lower case with a dot", e)}
		}
		if err := check("extension "+e, f); err != nil {
			return nil, err
		}
	}
	for n, f := range lx.Families.Names {
		if err := check("name "+n, f); err != nil {
			return nil, err
		}
	}
	for n, f := range lx.Families.NamePrefixes {
		if err := check("name prefix "+n, f); err != nil {
			return nil, err
		}
	}
	for f, s := range lx.FamiliesSyntax {
		for _, b := range s.Block {
			if b[0] == "" || b[1] == "" {
				return nil, &Error{CodeSyntax, fmt.Sprintf("family %s: empty block delimiter", f)}
			}
		}
		for q, form := range s.Interp {
			switch form {
			case "dollar_brace", "hash_brace", "brace":
			default:
				return nil, &Error{CodeSyntax, fmt.Sprintf("family %s: interpolation form %q of quote %q is unknown", f, form, q)}
			}
		}
	}
	lx.funcKw, lx.typeKw, lx.ctlKw = set(lx.DeclKeywords.Func), set(lx.DeclKeywords.Type), set(lx.ControlKeywords)
	lx.modKw, lx.impKw = set(lx.AssignModifiers), set(lx.ImportCalls)
	v := lx.Values
	lx.valSets = map[string]map[string]bool{
		"transparent_calls": set(v.TransparentCalls), "transparent_methods": set(v.TransparentMethods),
		"replace_methods": set(v.ReplaceMethods), "path_appenders": set(v.PathAppenders), "format_calls": set(v.FormatCalls),
		"env_roots": set(v.EnvRoots), "env_calls": set(v.EnvCalls),
	}
	lx.verbOf = map[string]string{}
	for v, names := range lx.Calls.Verbs {
		for _, n := range names {
			lx.verbOf[n] = strings.ToUpper(v)
		}
	}
	c := lx.Calls
	lx.callSet = map[string]map[string]bool{
		"chain_urls": set(c.ChainURLs), "url_keys": set(c.URLKeys), "method_keys": set(c.MethodKeys),
		"link_calls": set(c.LinkSinks.Calls), "link_assigns": set(c.LinkSinks.Assigns),
		"base_keys": set(c.BaseSetters.Keys), "ctor_keys": set(c.BaseSetters.CtorKeys), "base_calls": set(c.BaseSetters.Calls),
		"base_ctors": set(c.BaseSetters.Constructors), "base_clients": set(c.BaseSetters.Clients),
		"non_client": set(c.NonClientReceivers),
	}
	lx.initDeploy()
	r := &lx.Routes
	r.sets = map[string]map[string]bool{
		"engine_exts": set(r.EngineExts), "verb_affixes": set(r.VerbAffixes), "path_annots": set(r.PathAnnots),
		"path_args": set(r.PathArgs), "verb_args": set(r.VerbArgs), "verb_arg_calls": set(r.VerbArgCalls),
		"route_head_calls": set(r.RouteHeadCalls), "mount_callers": set(r.MountCallers), "path_wrappers": set(r.PathWrappers),
		"scope_prefix_args": set(r.ScopePrefixArgs), "derive_calls": set(r.DeriveCalls), "own_prefix_calls": set(r.OwnPrefixCalls),
		"verb_path_calls": set(r.VerbPathCalls), "mount_wrappers": set(r.MountWrappers), "verbless_calls": set(r.VerblessCalls),
		"slashless_exts": set(r.SlashlessExts), "route_receivers": set(r.RouteReceivers), "include_calls": set(r.IncludeCalls), "replace_mounts": set(r.ReplaceMounts),
		"symbol_path_exts": set(r.SymbolPathExts), "prefix_head_calls": set(r.PrefixHeadCalls), "sub_router_ctors": set(r.SubRouterCtors), "file_calls": set(r.FileCalls),
		"viewset_registers": set(r.Viewsets.Registers), "root_routers": set(r.Viewsets.RootRouters),
	}
	r.verbWord, r.verbMeth = map[string]string{}, map[string]string{}
	for v, ws := range r.VerbWords {
		for _, w := range ws {
			r.verbWord[w] = strings.ToUpper(v)
		}
	}
	for v, ws := range r.VerbMethods {
		for _, w := range ws {
			r.verbMeth[w] = strings.ToUpper(v)
		}
	}
	return &lx, nil
}

// VerbOf returns the HTTP verb a callee name states ("" when it states none).
func (lx *Lexicon) VerbOf(name string) string { return lx.verbOf[name] }

// CallWord says name is a row of a list of the calls section: chain_urls,
// url_keys, method_keys, link_calls, link_assigns, base_keys, base_calls,
// base_ctors, base_clients, non_client.
func (lx *Lexicon) CallWord(list, name string) bool { return lx.callSet[list][name] }

// SinkOf returns the request-sink rows that name a callee.
func (lx *Lexicon) SinkOf(name string) []SinkRow {
	var out []SinkRow
	for _, r := range lx.Calls.RequestSinks {
		for _, n := range r.Names {
			if n == name {
				out = append(out, r)
				break
			}
		}
	}
	return out
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

var (
	defaultOnce sync.Once
	defaultLx   *Lexicon
	defaultErr  error
)

// Default is the embedded lexicon. It panics only if the shipped file is
// broken, which the tests of this package catch.
func Default() *Lexicon {
	defaultOnce.Do(func() { defaultLx, defaultErr = Parse(builtin.LexiconYAML) })
	if defaultErr != nil {
		panic(defaultErr)
	}
	return defaultLx
}

// FamilyOf names the family of a file path, "" when the lexicon does not know it.
func (lx *Lexicon) FamilyOf(p string) string {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(p, "\\", "/")))
	if f, ok := lx.Families.Names[base]; ok {
		return f
	}
	for pre, f := range lx.Families.NamePrefixes {
		if strings.HasPrefix(base, pre) {
			return f
		}
	}
	return lx.Families.Ext[path.Ext(base)]
}

// Syntax returns the syntax of a family.
func (lx *Lexicon) Syntax(family string) (Syntax, bool) {
	s, ok := lx.FamiliesSyntax[family]
	return s, ok
}

// IsFuncKeyword, IsTypeKeyword and IsControlKeyword classify an identifier.
func (lx *Lexicon) IsFuncKeyword(s string) bool    { return lx.funcKw[s] }
func (lx *Lexicon) IsTypeKeyword(s string) bool    { return lx.typeKw[s] }
func (lx *Lexicon) IsControlKeyword(s string) bool { return lx.ctlKw[s] }

// IsAssignModifier says a word may precede a declared name; IsImportCall says
// a word imports the module that follows it.
func (lx *Lexicon) IsAssignModifier(s string) bool { return lx.modKw[s] }
func (lx *Lexicon) IsImportCall(s string) bool     { return lx.impKw[s] }

// IsTestPath reports whether p looks like a test file.
func (lx *Lexicon) IsTestPath(p string) bool {
	p = strings.ReplaceAll(p, "\\", "/")
	parts := strings.Split(p, "/")
	for _, d := range parts[:len(parts)-1] {
		if lx.isTestDir(d) {
			return true
		}
	}
	base := parts[len(parts)-1]
	t := lx.TestPaths
	for _, s := range t.FileSuffix {
		if strings.HasSuffix(base, s) {
			return true
		}
	}
	for _, s := range t.FileNames {
		if base == s {
			return true
		}
	}
	for _, r := range t.FilePrefixExt {
		if strings.HasPrefix(base, r.Prefix) && strings.HasSuffix(base, r.Ext) {
			return true
		}
	}
	for _, mid := range t.FileInfixExt.Infix {
		for _, ext := range t.FileInfixExt.Ext {
			if strings.HasSuffix(base, mid+ext) {
				return true
			}
		}
	}
	return false
}

func (lx *Lexicon) isTestDir(d string) bool {
	l := strings.ToLower(d)
	t := lx.TestPaths
	for _, s := range t.DirExact {
		if l == s {
			return true
		}
	}
	for _, s := range t.DirSuffix {
		if strings.HasSuffix(l, s) {
			return true
		}
	}
	for _, s := range t.DirSuffixCase {
		if strings.HasSuffix(d, s) {
			return true
		}
	}
	for _, s := range t.DirSuffixSep {
		if strings.HasSuffix(l, s) {
			return true
		}
	}
	return false
}

// IsGenerated reports whether a file is generated: a path marker, or a head
// marker in the first 2 KiB of its text (head may be empty).
func (lx *Lexicon) IsGenerated(p, head string) bool {
	p = strings.ReplaceAll(p, "\\", "/")
	for _, m := range lx.Generated.Path {
		if strings.Contains(p, m) {
			return true
		}
	}
	if len(head) > 2048 {
		head = head[:2048]
	}
	for _, m := range lx.Generated.Head {
		if strings.Contains(head, m) {
			return true
		}
	}
	return false
}

// ValueWord says name is a row of the named list of the values section
// (transparent_calls, transparent_methods, replace_methods, path_appenders,
// format_calls, env_roots, env_calls).
func (lx *Lexicon) ValueWord(list, name string) bool { return lx.valSets[list][name] }

// DottedSuffix says the dotted callee ends, at a name boundary, with a row of
// the list: ["os","environ","get"] ends with the row "environ.get".
func (lx *Lexicon) DottedSuffix(list string, names []string) (row string, ok bool) {
	var rows []string
	switch list {
	case "env_calls":
		rows = lx.Values.EnvCalls
	case "env_roots":
		rows = lx.Values.EnvRoots
	case "format_calls":
		rows = lx.Values.FormatCalls
	case "path_appenders":
		rows = lx.Values.PathAppenders
	}
	joined := strings.Join(names, ".")
	for _, r := range rows {
		rr := strings.ReplaceAll(r, "::", ".")
		if joined == rr || strings.HasSuffix(joined, "."+rr) {
			return r, true
		}
	}
	return "", false
}

// BuildCond is a condition on the module's build files: all of Has appear and
// none of Lacks does (a marker is a whole artifact name: `x` does not match `x-y`).
type BuildCond struct {
	Has   []string `yaml:"has"`
	Lacks []string `yaml:"lacks"`
}

// ConfigKeyRow is one row of routes.unit_prefix.config_keys.
type ConfigKeyRow struct {
	Keys        []string  `yaml:"keys"`
	Layer       string    `yaml:"layer"`
	Framework   string    `yaml:"framework"`
	SkipIfBuild BuildCond `yaml:"skip_if_build"`
	OnlyAnnots  []string  `yaml:"only_annots"`
	OnlyFiles   []string  `yaml:"only_files"`
	Exts        []string  `yaml:"exts"`
}

// UnitAnnot is an annotation that prefixes every route of its module.
type UnitAnnot struct {
	Name      string   `yaml:"name"`
	Layer     string   `yaml:"layer"`
	Framework string   `yaml:"framework"`
	Exts      []string `yaml:"exts"`
}

// UnitCall is a call whose first argument prefixes every route of its application.
type UnitCall struct {
	Name       string   `yaml:"name"`
	Layer      string   `yaml:"layer"`
	Framework  string   `yaml:"framework"`
	ExcludeKey string   `yaml:"exclude_key"`
	Exts       []string `yaml:"exts"`
}

// Versioning describes a URI version segment.
type Versioning struct {
	Call         string   `yaml:"call"`
	TypeKey      string   `yaml:"type_key"`
	TypeValues   []string `yaml:"type_values"`
	PrefixKey    string   `yaml:"prefix_key"`
	DefaultKey   string   `yaml:"default_key"`
	TypeAnnotKey string   `yaml:"type_annot_key"`
	MethodAnnot  string   `yaml:"method_annot"`
	Framework    string   `yaml:"framework"`
	Exts         []string `yaml:"exts"`
}

// UnitFile is a key of a config file that prefixes the routes beside it.
type UnitFile struct {
	FilePrefix string   `yaml:"file_prefix"`
	Key        string   `yaml:"key"`
	Layer      string   `yaml:"layer"`
	Framework  string   `yaml:"framework"`
	Only       string   `yaml:"only"`
	Exts       []string `yaml:"exts"`
}

// ServletTable describes a servlet descriptor.
type ServletTable struct {
	File             string   `yaml:"file"`
	Servlet          string   `yaml:"servlet"`
	Mapping          string   `yaml:"mapping"`
	Name             string   `yaml:"name"`
	Class            string   `yaml:"class"`
	Pattern          string   `yaml:"pattern"`
	Containers       []string `yaml:"containers"`
	ContainerMarkers []string `yaml:"container_markers"`
}

// ContextRoot describes where a web archive's context root is written.
type ContextRoot struct {
	File      string   `yaml:"file"`
	Element   string   `yaml:"element"`
	BuildFile string   `yaml:"build_file"`
	Packaging string   `yaml:"packaging"`
	FinalName string   `yaml:"final_name"`
	RootNames []string `yaml:"root_names"`
}

// UnitPrefix is the routes.unit_prefix section.
type UnitPrefix struct {
	ConfigKeys   []ConfigKeyRow `yaml:"config_keys"`
	Annots       []UnitAnnot    `yaml:"annots"`
	Calls        []UnitCall     `yaml:"calls"`
	Versioning   Versioning     `yaml:"versioning"`
	Files        []UnitFile     `yaml:"files"`
	ServletTable ServletTable   `yaml:"servlet_table"`
	ContextRoot  ContextRoot    `yaml:"context_root"`
	// ContainerImports: an application prefix applies to the files that import one of these module paths.
	ContainerImports []string `yaml:"container_imports"`
}

// FSRoute is one row of routes.filesystem_routes.
type FSRoute struct {
	Glob             string `yaml:"glob"`
	Strip            string `yaml:"strip"`
	VerbsFromExports bool   `yaml:"verbs_from_exports"`
}

// ParamSyntax spells the segments of a filesystem route.
type ParamSyntax struct {
	Open       string `yaml:"open"`
	Close      string `yaml:"close"`
	Rest       string `yaml:"rest"`
	GroupOpen  string `yaml:"group_open"`
	GroupClose string `yaml:"group_close"`
}

// ObjectKeys are the keys of a route given as an options object.
type ObjectKeys struct {
	Path   []string `yaml:"path"`
	Method []string `yaml:"method"`
}

// ImplicitRoute is a route a call registers by itself.
type ImplicitRoute struct {
	Call     string `yaml:"call"`
	Receiver string `yaml:"receiver"` // the call's qualifier, "" for any
	Key      string `yaml:"key"`      // the option that names the path
	Default  string `yaml:"default"`  // the path when the call names none
	Method   string `yaml:"method"`
	// Bare: the route is served outside the unit-wide prefixes (a GraphQL endpoint under no global prefix).
	Bare bool `yaml:"bare"`
}

// PathToken is a placeholder of a path written in an annotation that stands for a name the code gives
// elsewhere: the type's name (`[controller]`), the method's, a version an annotation states.
type PathToken struct {
	Token string   `yaml:"token"`
	From  string   `yaml:"from"` // type | method | annot
	Strip []string `yaml:"strip"`
	Lower bool     `yaml:"lower"`
	Annot string   `yaml:"annot"`
	// TrimSuffix is cut off the annotation's value, Prefix put before it.
	TrimSuffix string `yaml:"trim_suffix"`
	Prefix     string `yaml:"prefix"`
}

// ResourceRoute is one route of a resource action.
type ResourceRoute struct {
	Verb string `yaml:"verb"`
	Path string `yaml:"path"`
}

// ResourceRow: calls that register the conventional routes of a named resource, the routes of each
// action, and the actions registered when the call names none.
type ResourceRow struct {
	Calls   []string                   `yaml:"calls"`
	Exts    []string                   `yaml:"exts"`
	Actions map[string][]ResourceRoute `yaml:"actions"`
	Default []string                   `yaml:"default"`
}

// ResourceFilters name the keyword argument or chained call that narrows a resource's actions.
type ResourceFilters struct {
	Only   string `yaml:"only"`
	Except string `yaml:"except"`
}

// RouteFileRow: a call whose keyword arguments name route files and give each its prefix
// (`withRouting(api: 'routes/api.php')`), a key that overrides the prefix, a key that is a route of its own.
type RouteFileRow struct {
	Call       string            `yaml:"call"`
	Prefixes   map[string]string `yaml:"prefixes"` // file key -> default prefix
	PrefixKeys map[string]string `yaml:"prefix_keys"`
	RouteKey   string            `yaml:"route_key"`
	RouteVerb  string            `yaml:"route_verb"`
}

// ViewsetAction is the route a conventional method name stands for.
type ViewsetAction struct {
	Verb   string `yaml:"verb"`
	Detail bool   `yaml:"detail"`
}

// Viewsets is the convention of a type that serves a resource through named methods and is
// registered on a router under one prefix: the methods its base classes provide, the methods
// it defines, the decorator that adds a route, the routers that add a root route.
type Viewsets struct {
	Registers       []string                 `yaml:"registers"`
	Actions         map[string]ViewsetAction `yaml:"actions"`
	Bases           map[string][]string      `yaml:"bases"`
	DetailParam     string                   `yaml:"detail_param"`
	LookupKeys      []string                 `yaml:"lookup_keys"`
	ActionDecorator string                   `yaml:"action_decorator"`
	RootRouters     []string                 `yaml:"root_routers"`
	RootOff         string                   `yaml:"root_off"`
}

// ModuleManifest names the file that states the module path of the directory it stands in
// (go.mod `module x`), and the pattern that reads it; an import path that starts with the
// module path names a directory below the manifest's.
type ModuleManifest struct {
	File    string `yaml:"file"`
	Pattern string `yaml:"pattern"`
}

// Routes is the routes section.
type Routes struct {
	EngineExts       []string            `yaml:"engine_exts"`
	VerbWords        map[string][]string `yaml:"verb_words"`
	VerbAffixes      []string            `yaml:"verb_affixes"`
	VerbMethods      map[string][]string `yaml:"verb_methods"`
	PathAnnots       []string            `yaml:"path_annots"`
	PathArgs         []string            `yaml:"path_args"`
	VerbArgs         []string            `yaml:"verb_args"`
	VerbArgCalls     []string            `yaml:"verb_arg_calls"`
	RouteHeadCalls   []string            `yaml:"route_head_calls"`
	MountCallers     []string            `yaml:"mount_callers"`
	PathWrappers     []string            `yaml:"path_wrappers"`
	ScopePrefixArgs  []string            `yaml:"scope_prefix_args"`
	RouteObjectKeys  ObjectKeys          `yaml:"route_object_keys"`
	DeriveCalls      []string            `yaml:"derive_calls"`
	OwnPrefixCalls   []string            `yaml:"own_prefix_calls"`
	VerbPathCalls    []string            `yaml:"verb_path_calls"`
	MountWrappers    []string            `yaml:"mount_wrappers"`
	VerblessCalls    []string            `yaml:"verbless_calls"`
	SlashlessExts    []string            `yaml:"slashless_exts"`
	RouteReceivers   []string            `yaml:"route_receivers"`
	IncludeCalls     []string            `yaml:"include_calls"`
	ReplaceMounts    []string            `yaml:"replace_mounts"`
	Viewsets         Viewsets            `yaml:"viewsets"`
	SymbolPathExts   []string            `yaml:"symbol_path_exts"`
	PrefixHeadCalls  []string            `yaml:"prefix_head_calls"`
	SubRouterCtors   []string            `yaml:"sub_router_ctors"`
	FileCalls        []string            `yaml:"file_calls"`
	Resources        []ResourceRow       `yaml:"resources"`
	ResourceBlocks   map[string]string   `yaml:"resource_blocks"`
	ResourceFilters  ResourceFilters     `yaml:"resource_filters"`
	RouteFiles       []RouteFileRow      `yaml:"route_files"`
	PathTokens       []PathToken         `yaml:"path_tokens"`
	ModuleManifests  []ModuleManifest    `yaml:"module_manifests"`
	FilesystemRoutes []FSRoute           `yaml:"filesystem_routes"`
	PathParamSyntax  ParamSyntax         `yaml:"path_param_syntax"`
	ImplicitRoutes   []ImplicitRoute     `yaml:"implicit_routes"`
	GraphQLEndpoint  struct {
		DefaultPath string `yaml:"default_path"`
		Method      string `yaml:"method"`
	} `yaml:"graphql_endpoint"`
	UnitPrefix UnitPrefix `yaml:"unit_prefix"`

	sets     map[string]map[string]bool
	verbWord map[string]string
	verbMeth map[string]string
}

// RouteWord says name is a row of a list of the routes section: engine_exts, verb_affixes,
// path_annots, path_args, verb_args, verb_arg_calls, route_head_calls, mount_callers,
// path_wrappers, scope_prefix_args, derive_calls, own_prefix_calls.
func (lx *Lexicon) RouteWord(list, name string) bool { return lx.Routes.sets[list][name] }

// RouteVerb is the verb a word states as a callee or annotation name ("" for none, "ANY" for any).
func (lx *Lexicon) RouteVerb(name string) string { return lx.Routes.verbWord[name] }

// RouteVerbOfAnnot reads an annotation name against verb_words and verb_affixes.
func (lx *Lexicon) RouteVerbOfAnnot(name string) string {
	if v := lx.Routes.verbWord[name]; v != "" && v != "ANY" {
		return v
	}
	for _, a := range lx.Routes.VerbAffixes {
		for _, pre := range []string{"", a} {
			if pre == "" {
				if strings.HasSuffix(name, a) {
					if v := lx.Routes.verbWord[strings.TrimSuffix(name, a)]; v != "" && v != "ANY" {
						return v
					}
				}
			} else if strings.HasPrefix(name, a) {
				if v := lx.Routes.verbWord[strings.TrimPrefix(name, a)]; v != "" && v != "ANY" {
					return v
				}
			}
		}
	}
	return ""
}

// RouteVerbMethod is the verb a method name states by itself (doGet).
func (lx *Lexicon) RouteVerbMethod(name string) string { return lx.Routes.verbMeth[name] }

// EngineFile says the route engine reads the file (its extension is an engine_exts row).
func (lx *Lexicon) EngineFile(p string) bool {
	return lx.Routes.sets["engine_exts"][strings.ToLower(path.Ext(p))]
}

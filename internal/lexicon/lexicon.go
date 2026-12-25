// Package lexicon loads and validates scan/builtin/lexicon.yaml, the data file
// that holds every language and framework word of the lexical layer
// (internal/lexis) and of the path classifiers that used to live in the
// truth oracle. Code reads rows from here; it never spells a framework.
package lexicon

import (
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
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
	// InterpPrefixes: the words written right before a quote that make the string a template (`s"$x"`, `f"$x"`); the
	// word is no value of its own (spec W12c D4).
	InterpPrefixes []string `yaml:"interp_prefixes"`
	// CommandCalls: a call may be written without parentheses (`get "/x", to: y`, `scope "/api" do`).
	CommandCalls bool `yaml:"command_calls"`
	// BlockCalls: a call may be only a trailing block, `name { }` or `"text".name { }` (Kotlin, Groovy, Scala DSLs).
	BlockCalls bool `yaml:"block_calls"`
	// PairArrow: `=>` separates a key from a value (Ruby, PHP, Elixir); elsewhere it opens a lambda body.
	PairArrow bool `yaml:"pair_arrow"`
	// LambdaWords: words that open an anonymous function without a declaration keyword (`lambda v: ..`).
	LambdaWords []string `yaml:"lambda_words"`
	// RefSeparators: what joins the segments of a reference to a declaration (`a.b`, `a::b`, `$a->b`, `A\B`).
	RefSeparators []string `yaml:"ref_separators"`
	// RefLeaders: what may stand before a reference without being part of it (`&f`, `$x`, `\A`, `::f`, `@x`).
	RefLeaders []string `yaml:"ref_leaders"`
	// NewPrefix: the word that builds a value before its type (`new A(..)`); NewMember: the member that builds
	// one after it (`A.new`, `A::new`).
	NewPrefix []string `yaml:"new_prefix"`
	NewMember []string `yaml:"new_member"`
	// BlockWords: a word that opens a block handed to the call before it (`f(x) do ... end`).
	BlockWords []string `yaml:"block_words"`
	// MemberArrow: `->` selects a member (`$a->b`); elsewhere it opens a lambda body (`x -> ..`).
	MemberArrow bool `yaml:"member_arrow"`
	// SelfLeaders: what stands before a field name to mean the field of the implicit receiver (`@root`).
	SelfLeaders []string `yaml:"self_leaders"`
	// VarSigils: what stands before the name of a variable or a parameter without being part of the name (`$ctx`).
	VarSigils []string `yaml:"var_sigils"`
	// LambdaArrows: what separates the parameters of a function literal from its body (`(a) => ..`, `(a) -> ..`).
	LambdaArrows []string `yaml:"lambda_arrows"`
	// SelfWords: the names of the receiver a method gets implicitly (`self`, `this`, `cls`, `$this`).
	SelfWords []string `yaml:"self_words"`
	// AmbientImports: an import that binds no name makes the names of its module available (`using A.B;`, `require "x"`).
	AmbientImports bool `yaml:"ambient_imports"`
	// SupertypeWords: the words that introduce the supertypes of a type declaration (`extends`, `implements`).
	SupertypeWords []string `yaml:"supertype_words"`
	// DefaultExport: patterns (without the name) of a statement that exports one name as the file's default.
	DefaultExport []string `yaml:"default_export"`
	// BasesInParens: the supertypes of a type are the parenthesised list after its name (`class A(Base):`); elsewhere
	// a parenthesised list after the name holds the constructor's parameters.
	BasesInParens bool `yaml:"bases_in_parens"`
	// Strings: the quotes that open a string literal when the family lists them (the fallback syntax); a family that
	// lists none reads the quotes its lexer knows.
	Strings []string `yaml:"strings"`
	// WordQuotes: the quotes (a subset of Strings) that are no string opener right after a word byte (`don't`, a
	// prime): only the fallback syntax asks for it.
	WordQuotes []string `yaml:"word_quotes"`
	// ConcatOps: what joins two operands of a path written in the family (`a + "/x"`, `a . "/x"`); empty = the
	// default of families_fallback.
	ConcatOps []string `yaml:"concat_ops"`
}

// FallbackFamily is the name of the syntax a file no family lists is read with (spec W12 B2).
const FallbackFamily = "fallback"

// FamiliesFallback is the syntax of a file no family lists and no non_code_exts row names (spec W12 B2): the string
// quotes, and the comment openers the file's own text chooses from (the opener that starts the most lines of the
// file, see lexis.InferComments). Language words are not here: the file has none the lexicon knows.
type FamiliesFallback struct {
	Strings         []string    `yaml:"strings"`
	LineCandidates  []string    `yaml:"line_candidates"`
	BlockCandidates [][2]string `yaml:"block_candidates"`
	RefSeparators   []string    `yaml:"ref_separators"`
	// WordQuotes: quotes that open no string right after a word byte (`don't`, a prime).
	WordQuotes []string `yaml:"word_quotes"`
	// The words of a path written as an expression, for the fallback syntax and as the default of every family
	// (spec W12 B4): the quotes of a literal, what joins operands, what opens an interpolation inside a literal,
	// the receiver words and the sigils that may stand before a reference.
	TargetQuotes  []string `yaml:"target_quotes"`
	ConcatOps     []string `yaml:"concat_ops"`
	InterpOpeners []string `yaml:"interp_openers"`
	SelfWords     []string `yaml:"self_words"`
	VarSigils     []string `yaml:"var_sigils"`
	SelfLeaders   []string `yaml:"self_leaders"`
}

// TargetSyntax is how a path written as an expression is spelled in a family (spec W12 B4).
type TargetSyntax struct {
	Quotes, ConcatOps, InterpOpeners []string
	RefSeparators, SelfWords, Sigils []string
	// InterpPrefixes: the words that stand right before a quote and make the string a template (`s"$x"`)
	InterpPrefixes []string
	// WordInterp: a quoted string carries `$word` without braces (the family's interp form dollar_brace_word)
	WordInterp bool
}

// TargetSyntax gives the spelling of an expression in a family: the family's own reference words when its row
// lists the family, the fallback's otherwise; operators, quotes and interpolation openers default to the fallback's
// and a family row overrides the operators.
func (lx *Lexicon) TargetSyntax(family string) TargetSyntax {
	fb := lx.FamiliesFallback
	ts := TargetSyntax{Quotes: fb.TargetQuotes, ConcatOps: fb.ConcatOps, InterpOpeners: fb.InterpOpeners,
		RefSeparators: fb.RefSeparators, SelfWords: fb.SelfWords, Sigils: append(append([]string{}, fb.VarSigils...), fb.SelfLeaders...)}
	if s, ok := lx.FamiliesSyntax[family]; ok && family != FallbackFamily {
		ts.RefSeparators, ts.SelfWords = s.RefSeparators, s.SelfWords
		ts.Sigils = append(append([]string{}, s.VarSigils...), s.SelfLeaders...)
		ts.InterpPrefixes = s.InterpPrefixes
		for _, form := range s.Interp {
			ts.WordInterp = ts.WordInterp || form == "dollar_brace_word"
		}
		if len(s.ConcatOps) > 0 {
			ts.ConcatOps = s.ConcatOps
		}
	}
	return ts
}

// On says the lexicon has a fallback syntax at all.
func (fb FamiliesFallback) On() bool {
	return len(fb.Strings) > 0 || len(fb.LineCandidates) > 0 || len(fb.BlockCandidates) > 0
}

// FallbackFile says a file is read with the fallback syntax: the lexicon has one, no family lists the file and
// its extension is no data or document extension (spec W12 B2). The caller still checks that the content is text.
func (lx *Lexicon) FallbackFile(p string) bool {
	return lx.FamiliesFallback.On() && lx.FamilyOf(p) == "" && !lx.NonCodeExt(p)
}

// SourceExtFile says a file is read as source because of its extension: a family lists the extension, or the
// fallback syntax reads the file. An extension of data or documents never is, and a family a file has by its name
// (a Dockerfile.dev) says nothing about its extension.
func (lx *Lexicon) SourceExtFile(p string) bool {
	if lx.NonCodeExt(p) {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(p, "\\", "/")))
	return lx.Families.Ext[path.Ext(base)] != "" || lx.FallbackFile(p)
}

// NonCodeExt says the file's extension is one of data or documents.
func (lx *Lexicon) NonCodeExt(p string) bool {
	return HasWord(lx.Families.NonCodeExts, strings.ToLower(filepath.Ext(p)))
}

// StyleFile says the file is a style sheet.
func (lx *Lexicon) StyleFile(p string) bool {
	return HasWord(lx.Families.StyleExts, strings.ToLower(filepath.Ext(p)))
}

// Families maps files to a family name.
type Families struct {
	// Interpreters: the interpreter a shebang names -> an extension of the family it runs (spec W9 R7: a file no
	// extension lists is read as that family). The extension lists get no new rows.
	Interpreters map[string]string `yaml:"interpreters"`
	// NonCodeExts: extensions of data and documents; a file with one is never read as source by its content.
	NonCodeExts []string `yaml:"non_code_exts"`
	// StyleExts: extensions of style sheets.
	StyleExts    []string          `yaml:"style_exts"`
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
	DirExact  []string `yaml:"dir_exact"`
	DirSuffix []string `yaml:"dir_suffix"`
	// DirSuffixNot are directory names (lower-cased) that end with a dir_suffix word and are no test
	// directory: contests, protests.
	DirSuffixNot  []string `yaml:"dir_suffix_not"`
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
	// ConstructorNames are the names a constructor is declared under; a call names its class.
	ConstructorNames []string `yaml:"constructor_names"`
	// TrueWords, FalseWords and NullWords are the words that are values, not names.
	TrueWords  []string `yaml:"true_words"`
	FalseWords []string `yaml:"false_words"`
	NullWords  []string `yaml:"null_words"`
	// ReturnWords open the statement that returns a value from a function.
	ReturnWords []string `yaml:"return_words"`
	// DefaultOps are the operators and words that give a read a literal fallback: `read() or "d"`, `read() ?? "d"`.
	DefaultOps []string `yaml:"default_ops"`
	// DefaultOpsBefore are the operators that hand a read to the call written in front of them, whose literal argument is
	// the read's fallback: `orElse "d" <| read "KEY"` (spec W12f F3).
	DefaultOpsBefore []string `yaml:"default_ops_before"`
	// ChainLinks are the marks that sit inside a name chain without being a reference separator of the family
	// (`a?.b`, `a!.b`): a statement's name chain is read through them (spec W12f F7).
	ChainLinks []string `yaml:"chain_links"`
}

// SinkRow is one row of calls.request_sinks.
type SinkRow struct {
	Names         []string `yaml:"names"`
	Default       string   `yaml:"default"`
	GraphQL       bool     `yaml:"graphql"`
	ReceiverCtors []string `yaml:"receiver_ctors"`
	// GlobalExts: the file extensions where the platform provides the name (calls_global.go).
	GlobalExts []string `yaml:"global_exts"`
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
	// NamedPathOnly: the path is read only from PathArgs, never from a positional argument.
	NamedPathOnly bool `yaml:"named_path_only"`
}

// ClientDecl are the declarative-client spellings.
type ClientDecl struct {
	// Exts are the extensions of the files declarative clients are read in (empty: every code file).
	Exts        []string    `yaml:"exts"`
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
	GraphQLDocuments   GraphQLDocuments    `yaml:"graphql_documents"`
	GraphQLServer      GraphQLServer       `yaml:"graphql_server"`
	SDKExts            []string            `yaml:"sdk_exts"`
	SDKHosts           map[string][]string `yaml:"sdk_hosts"`
	// SDKOverrideKeys are the options that move a vendor client to another host: a call that passes one
	// leaves the client's host unknown, so the file states no call to the vendor's.
	SDKOverrideKeys []string `yaml:"sdk_override_keys"`
}

// GraphQLServer is how a code-first GraphQL server (Pothos, Nexus) declares its root fields: each field is
// the endpoint a resolver of that kind produces (graph/server_graphql.go). Field, Fields, Type: the call
// that declares one field (`b.queryField('name', ..)`), the fields of a root kind (`queryFields(t => ({..}))`)
// or the root type with a fields option (`queryType({fields: t => ({..})})`) -> the method of that kind.
// Extend: the call that declares fields inside a type (`extendType({type: 'Query', definition(t) {..}})`)
// -> the option that names the type; RootTypes: a type name -> the method. DefinitionKeys: the options that
// hold the field-declaring function; FieldMethods: the methods of its parameter that declare one field.
type GraphQLServer struct {
	Exts           []string          `yaml:"exts"`
	Field          map[string]string `yaml:"field"`
	Fields         map[string]string `yaml:"fields"`
	Type           map[string]string `yaml:"type"`
	FieldsKey      string            `yaml:"fields_key"`
	Extend         map[string]string `yaml:"extend"`
	RootTypes      map[string]string `yaml:"root_types"`
	DefinitionKeys []string          `yaml:"definition_keys"`
	FieldMethods   []string          `yaml:"field_methods"`
	// BuilderPackages: a class imported from one of them and constructed (`new SchemaBuilder(..)`) is a schema
	// builder, and so is a variable made from a builder (`agentSurfaceBuilder(builder, ..)`) or imported from a
	// repository file that holds one. NexusPackages: the names a file imports from them declare Nexus fields.
	// A call on any other receiver (`search.queryField(..)`) declares nothing.
	BuilderPackages []string `yaml:"builder_packages"`
	NexusPackages   []string `yaml:"nexus_packages"`
}

// GraphQLDocuments is where client GraphQL operations are written: files that are a document, the
// tags and extensions of the code that holds documents in templates, the operation keywords (each
// with the method of the endpoint a resolver of that kind has) and the root fields that name no endpoint.
type GraphQLDocuments struct {
	Tags       []string          `yaml:"tags"`
	DocExts    []string          `yaml:"doc_exts"`
	CodeExts   []string          `yaml:"code_exts"`
	Operations map[string]string `yaml:"operations"`
	SkipFields []string          `yaml:"skip_fields"`
	// DocumentSuffix, HookPrefix, HookModifiers and KindSuffixes are the names codegen gives what an
	// operation named N becomes: NDocument, use<N><Modifier>Query.
	DocumentSuffix string            `yaml:"document_suffix"`
	HookPrefix     string            `yaml:"hook_prefix"`
	HookModifiers  []string          `yaml:"hook_modifiers"`
	KindSuffixes   map[string]string `yaml:"kind_suffixes"`
	// Codegen output holds a copy of every document: a file whose path holds one of GeneratedPaths, or
	// whose text matches one of GeneratedPatterns (regular expressions) and imports one of GeneratedImports,
	// is read for no operation and no use.
	GeneratedPaths    []string `yaml:"generated_paths"`
	GeneratedPatterns []string `yaml:"generated_patterns"`
	GeneratedImports  []string `yaml:"generated_imports"`
}

// ImportRule says how the import specifiers of the files with these
// extensions name repository files. Bare: "repo_path" (a specifier is a path
// from some source root of the repository: dotted packages, Go paths) or
// "rooted" (a specifier is a repository path only after an alias prefix or
// when its first element is a directory of the repository; anything else is a
// package of an ecosystem). TailFallback lets a dotted specifier match by its
// last two elements when no path or directory matched.
type ImportRule struct {
	Exts          []string `yaml:"exts"`
	Bare          string   `yaml:"bare"`
	AliasPrefixes []string `yaml:"alias_prefixes"`
	TailFallback  bool     `yaml:"tail_fallback"`
}

// SourceLimits bound what the scan reads as source. A file over MaxBytes, or a
// file that is a bundle (a line longer than MaxLineBytes, or at least
// DenseMinBytes of text with an average line longer than DenseAvgLine), is not
// lexed; the scan records why in the ledger.
type SourceLimits struct {
	MaxBytes      int `yaml:"max_bytes"`
	MaxLineBytes  int `yaml:"max_line_bytes"`
	DenseMinBytes int `yaml:"dense_min_bytes"`
	DenseAvgLine  int `yaml:"dense_avg_line"`
}

// Skip codes of SourceSkip.
const (
	SkipOversize = "oversize"
	SkipMinified = "minified"
)

// SourceSkip says why a source file must not be lexed: "" when it may be.
// The detail is a sentence for the ledger.
func (lx *Lexicon) SourceSkip(src []byte) (code, detail string) {
	l := lx.SourceLimits
	if l.MaxBytes > 0 && len(src) > l.MaxBytes {
		return SkipOversize, fmt.Sprintf("%d bytes, over the %d byte limit", len(src), l.MaxBytes)
	}
	longest, lines, cur := 0, 1, 0
	for _, c := range src {
		if c == '\n' {
			if cur > longest {
				longest = cur
			}
			cur = 0
			lines++
			continue
		}
		cur++
	}
	if cur > longest {
		longest = cur
	}
	if l.MaxLineBytes > 0 && longest > l.MaxLineBytes {
		return SkipMinified, fmt.Sprintf("a line of %d bytes (limit %d): a bundled or generated file", longest, l.MaxLineBytes)
	}
	if l.DenseMinBytes > 0 && l.DenseAvgLine > 0 && len(src) >= l.DenseMinBytes && len(src)/lines > l.DenseAvgLine {
		return SkipMinified, fmt.Sprintf("%d bytes in %d lines (average over %d): a bundled or generated file", len(src), lines, l.DenseAvgLine)
	}
	return "", ""
}

// DeclRow is a declaration the scan reads by shape: in files of Exts, every match of Pattern
// (a regular expression whose first group is the declared name) declares one thing.
type DeclRow struct {
	Exts    []string `yaml:"exts"`
	Pattern string   `yaml:"pattern"`

	re *regexp.Regexp
}

// Declarations are the things a file declares by a statement of its own language, read without a model.
type Declarations struct {
	// Models: a schema statement that defines a stored model (a table).
	Models []DeclRow `yaml:"models"`
}

// DeclaredIn returns the compiled rows of a list that read files with the extension of file.
func (d *Declarations) modelRows(file string) []*regexp.Regexp {
	ext := strings.ToLower(path.Ext(file))
	var out []*regexp.Regexp
	for i := range d.Models {
		for _, e := range d.Models[i].Exts {
			if e == ext {
				out = append(out, d.Models[i].re)
			}
		}
	}
	return out
}

// ModelDecls lists the models a file's text declares: name and 1-based line of each match.
func (lx *Lexicon) ModelDecls(file string, src []byte) []DeclMatch {
	var out []DeclMatch
	for _, re := range lx.Declarations.modelRows(file) {
		for _, m := range re.FindAllSubmatchIndex(src, -1) {
			if len(m) < 4 || m[2] < 0 {
				continue
			}
			line := 1 + strings.Count(string(src[:m[2]]), "\n")
			out = append(out, DeclMatch{Name: string(src[m[2]:m[3]]), Line: line})
		}
	}
	return out
}

// DeclMatch is one declaration found by a DeclRow.
type DeclMatch struct {
	Name string
	Line int
}

// SkipDirRow lists directories whose files are built output or vendored code.
// Exts limits the row to particular file extensions. KeepUnder lists ancestor
// directory segments that exempt a match (such as a target package under src).
// Below, when set, limits the row to files under one of the named subdirectories
// of the matched directory (`target/classes/`: the resources a Maven build copies).
type SkipDirRow struct {
	Dirs      []string `yaml:"dirs"`
	Exts      []string `yaml:"exts"`
	KeepUnder []string `yaml:"keep_under"`
	Below     []string `yaml:"below"`
}

// InSkippedDir reports whether the scan excludes a file on account of its
// directories. Directory segments are exact-case and extensions are case-insensitive.
func (lx *Lexicon) InSkippedDir(p string) bool {
	p = strings.ReplaceAll(p, "\\", "/")
	return lx.inSkippedDir(path.Dir(p), strings.ToLower(path.Ext(p)))
}

// SkipDirectory reports whether the scan can prune an entire directory.
// Extension-limited rules still apply to individual files in the walk.
func (lx *Lexicon) SkipDirectory(p string) bool {
	return lx.inSkippedDir(strings.ReplaceAll(p, "\\", "/"), "")
}

func (lx *Lexicon) inSkippedDir(dir, ext string) bool {
	segments := strings.Split(dir, "/")
	for _, r := range lx.SkipDirs {
		if len(r.Exts) > 0 && !slices.Contains(r.Exts, ext) {
			continue
		}
		for i, segment := range segments {
			if slices.Contains(r.KeepUnder, segment) {
				break
			}
			if !slices.Contains(r.Dirs, segment+"/") {
				continue
			}
			if len(r.Below) == 0 || (i+1 < len(segments) && slices.Contains(r.Below, segments[i+1])) {
				return true
			}
		}
	}
	return false
}

// Imports is the import-resolution section.
type Imports struct {
	Rules        []ImportRule `yaml:"rules"`
	PathSuffixes []string     `yaml:"path_suffixes"`
}

// Lexicon is the parsed data file.
type Lexicon struct {
	Imports        Imports           `yaml:"imports"`
	SourceLimits   SourceLimits      `yaml:"source_limits"`
	SkipDirs       []SkipDirRow      `yaml:"skip_dirs"`
	Declarations   Declarations      `yaml:"declarations"`
	Families       Families          `yaml:"families"`
	FamiliesSyntax map[string]Syntax `yaml:"families_syntax"`
	// FamiliesFallback: the syntax of a file no family lists (spec W12 B2); it stays under Stripped and Poisoned.
	FamiliesFallback FamiliesFallback `yaml:"families_fallback"`
	DeclKeywords     DeclKeywords     `yaml:"decl_keywords"`
	ControlKeywords  []string         `yaml:"control_keywords"`
	// BlockNonCalls are words that open a block without being a call of it (`else {`, `try {`).
	BlockNonCalls   []string `yaml:"block_non_calls"`
	AssignModifiers []string `yaml:"assign_modifiers"`
	// LambdaModifiers are the words that may stand before a function literal (`async () => ..`, `move |x| ..`).
	LambdaModifiers []string         `yaml:"lambda_modifiers"`
	ImportCalls     []string         `yaml:"import_calls"`
	TestPaths       TestPaths        `yaml:"test_paths"`
	Generated       GeneratedMarkers `yaml:"generated_markers"`
	Values          Values           `yaml:"values"`
	Calls           Calls            `yaml:"calls"`
	Routes          Routes           `yaml:"routes"`
	Channels        Channels         `yaml:"channels"`
	Concepts        Concepts         `yaml:"concepts"`
	DeployEnvForms  DeployEnvForms   `yaml:"deploy_env_forms"`
	DeployUnitKeys  DeployUnitKeys   `yaml:"deploy_unit_keys"`
	SeedSourceExts  []string         `yaml:"seed_source_exts"`

	verbOf                              map[string]string
	callSet                             map[string]map[string]bool
	funcKw, typeKw, ctlKw, modKw, impKw map[string]bool
	blockNon                            map[string]bool
	valSets                             map[string]map[string]bool
	selfSet                             map[string]bool
	importRule                          map[string]int
}

// Channels is the channels section: how a channel name is spelled when a call passes both a container (an
// exchange, a queue) and the key the messages are routed by (spec W11 B4).
type Channels struct {
	// KeyRoleWords: a word of an identifier (snake_case, camelCase split) that marks the argument as the key
	// messages are routed or bound by.
	KeyRoleWords []string `yaml:"key_role_words"`
	// KeyWildcards: a segment of a routing key that matches any word; a key made only of these names no channel.
	KeyWildcards []string `yaml:"key_wildcards"`
	// Positional: calls whose key sits at a fixed position.
	Positional []PositionalRow `yaml:"positional"`
	// KeyedTransports: the transports whose channel is named by a routing key. A claim of another transport (a topic
	// of a log, a subject, a stream) is never renamed by the key a call passes.
	KeyedTransports []string `yaml:"keyed_transports"`
	// ProduceWords and ConsumeWords: a word of a callee's name that makes the call a publish or a bind. A publish call
	// names the key of a produced channel only, a bind call the key of a consumed one; a call with neither word serves both.
	ProduceWords []string `yaml:"produce_words"`
	ConsumeWords []string `yaml:"consume_words"`
	// WildcardOne matches exactly one dot-separated word of a key, WildcardMany any number of words (also none): the
	// topic semantics of the broker. A consumer named by a pattern joins every produced key the pattern matches.
	WildcardOne  []string `yaml:"wildcard_one"`
	WildcardMany []string `yaml:"wildcard_many"`
	// CSharpExts are the files of the C# family for the SignalR push rule (a hub push is a local push there, not a
	// topic); RazorExts are those of them whose imports are `@using X` lines (a Blazor component, a Razor view).
	CSharpExts []string `yaml:"csharp_exts"`
	RazorExts  []string `yaml:"razor_exts"`
}

// InCSharpFamily says the path is a C# source for the channel rule (.cs, and the Razor files that carry C#).
func (lx *Lexicon) InCSharpFamily(path string) bool {
	return hasFoldedExt(lx.Channels.CSharpExts, path)
}

// IsRazorFile says the path is a Razor file: its imports are `@using X` lines.
func (lx *Lexicon) IsRazorFile(path string) bool { return hasFoldedExt(lx.Channels.RazorExts, path) }

func hasFoldedExt(exts []string, path string) bool {
	e := strings.ToLower(filepath.Ext(path))
	for _, x := range exts {
		if strings.ToLower(x) == e {
			return true
		}
	}
	return false
}

// PositionalRow says that in a call of Callee the key is the argument at Key ("next": the one after the container,
// else an index), the container at Container when it is set. A row whose callee is a generic word carries Imports:
// the call counts only in a file with an import path that holds one of them.
type PositionalRow struct {
	Callee    string   `yaml:"callee"`
	Key       string   `yaml:"key"`
	Container *int     `yaml:"container"`
	Imports   []string `yaml:"imports"`
	// Role: produce (a publish call) or consume (a bind call); empty serves both.
	Role string `yaml:"role"`
	// MinArgs: the call has at least this many arguments (a shorter form of the same name is another call).
	MinArgs int `yaml:"min_args"`
}

// Concepts are generic words of the code that stand for an idea, not for a framework.
type Concepts struct {
	// PrefixWords: a name with one of these tokens (camelCase, snake_case, kebab-case split) holds the
	// path every route below some scope is served under: url_prefix, basePath, root_path, setGlobalPrefix.
	PrefixWords []string `yaml:"prefix_words"`
	// ModuleIndexStems: a file of one of these base names stands for its directory as a module (index.ts, __init__.py, mod.rs).
	ModuleIndexStems []string `yaml:"module_index_stems"`
}

// PrefixName says an identifier names a path prefix: one of its tokens is a prefix word, or `path`.
func (lx *Lexicon) PrefixName(name string) bool {
	for _, t := range NameTokens(name) {
		if t == "path" {
			return true
		}
		for _, w := range lx.Concepts.PrefixWords {
			if t == w {
				return true
			}
		}
	}
	return false
}

// PrefixCall says a callee name states a prefix by a word of its own (setMountPoint, withBasePath): a token of the
// name is a prefix word. `path` alone does not (it names a route, not a scope).
func (lx *Lexicon) PrefixCall(name string) bool {
	for _, t := range NameTokens(name) {
		for _, w := range lx.Concepts.PrefixWords {
			if t == w {
				return true
			}
		}
	}
	return false
}

// NameTokens splits an identifier at case changes, underscores, dashes and dots, lower-cased.
func NameTokens(name string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = nil
		}
	}
	rs := []rune(name)
	for i, r := range rs {
		switch {
		case r == '_' || r == '-' || r == '.' || r == '$' || r == ' ' || r == '@':
			flush()
		case r >= 'A' && r <= 'Z':
			if len(cur) > 0 && (!(rs[i-1] >= 'A' && rs[i-1] <= 'Z') || i+1 < len(rs) && rs[i+1] >= 'a' && rs[i+1] <= 'z') {
				flush()
			}
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return out
}

// ImportRuleOf returns the import rule that governs a file, its index (a
// group id: files of one rule import each other's kind) and whether there is one.
func (lx *Lexicon) ImportRuleOf(file string) (ImportRule, int, bool) {
	i, ok := lx.importRule[strings.ToLower(path.Ext(file))]
	if !ok {
		return ImportRule{}, -1, false
	}
	return lx.Imports.Rules[i], i, true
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
	if _, clash := lx.FamiliesSyntax[FallbackFamily]; clash {
		return nil, &Error{CodeSyntax, "families_syntax may not define the family " + FallbackFamily}
	}
	for _, q := range lx.FamiliesFallback.Strings {
		if len(q) != 1 {
			return nil, &Error{CodeSyntax, fmt.Sprintf("families_fallback: string quote %q must be one byte", q)}
		}
	}
	for _, o := range lx.FamiliesFallback.LineCandidates {
		if o == "" {
			return nil, &Error{CodeSyntax, "families_fallback: empty line comment candidate"}
		}
	}
	for _, b := range lx.FamiliesFallback.BlockCandidates {
		if b[0] == "" || b[1] == "" {
			return nil, &Error{CodeSyntax, "families_fallback: empty block comment candidate"}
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
			case "dollar_brace", "dollar_brace_word", "hash_brace", "brace":
			default:
				return nil, &Error{CodeSyntax, fmt.Sprintf("family %s: interpolation form %q of quote %q is unknown", f, form, q)}
			}
		}
	}
	lx.buildSets()
	for i := range lx.Declarations.Models {
		r := &lx.Declarations.Models[i]
		var err error
		if r.re, err = regexp.Compile(r.Pattern); err != nil {
			return nil, &Error{CodeSyntax, fmt.Sprintf("declarations.models[%d].pattern: %v", i, err)}
		}
	}
	cd := &lx.Routes.UnitPrefix.ConfigDocs
	for i := range cd.Files {
		r := &cd.Files[i]
		var err error
		if r.nameRe, err = regexp.Compile(r.Name); err != nil || r.Name == "" {
			return nil, &Error{CodeSyntax, fmt.Sprintf("unit_prefix.config_docs.files[%d].name %q: %v", i, r.Name, err)}
		}
		if r.Profile != "" {
			if r.profileRe, err = regexp.Compile(r.Profile); err != nil {
				return nil, &Error{CodeSyntax, fmt.Sprintf("unit_prefix.config_docs.files[%d].profile: %v", i, err)}
			}
		}
		if r.Format != "keys" && r.Format != "assign_lines" {
			return nil, &Error{CodeSyntax, fmt.Sprintf("unit_prefix.config_docs.files[%d].format %q must be keys or assign_lines", i, r.Format)}
		}
	}
	lx.importRule = map[string]int{}
	for i, r := range lx.Imports.Rules {
		switch r.Bare {
		case "repo_path", "rooted":
		default:
			return nil, &Error{CodeSyntax, fmt.Sprintf("imports.rules[%d]: bare %q must be repo_path or rooted", i, r.Bare)}
		}
		for _, e := range r.Exts {
			lx.importRule[e] = i
		}
	}
	lx.initDeploy()
	return &lx, nil
}

// buildSets derives the lookup tables from the rows; Stripped builds them again after emptying lists.
func (lx *Lexicon) buildSets() {
	lx.funcKw, lx.typeKw, lx.ctlKw = set(lx.DeclKeywords.Func), set(lx.DeclKeywords.Type), set(lx.ControlKeywords)
	lx.modKw, lx.impKw = set(lx.AssignModifiers), set(lx.ImportCalls)
	lx.blockNon = set(lx.BlockNonCalls)
	lx.selfSet = set(lx.SelfWordsAll())
	v := lx.Values
	lx.valSets = map[string]map[string]bool{
		"transparent_calls": set(v.TransparentCalls), "transparent_methods": set(v.TransparentMethods),
		"replace_methods": set(v.ReplaceMethods), "path_appenders": set(v.PathAppenders), "format_calls": set(v.FormatCalls),
		"env_roots": set(v.EnvRoots), "env_calls": set(v.EnvCalls), "constructor_names": set(v.ConstructorNames),
		"default_ops": set(v.DefaultOps), "default_ops_before": set(v.DefaultOpsBefore), "chain_links": set(v.ChainLinks),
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
		"non_client": set(c.NonClientReceivers), "non_client_lower": lowerSet(c.NonClientReceivers),
	}
	r := &lx.Routes
	r.sets = map[string]map[string]bool{
		"engine_exts": set(r.EngineExts), "mention_exts": set(r.MentionExts), "process_files": set(r.ProcessFiles), "verb_affixes": set(r.VerbAffixes), "path_annots": set(r.PathAnnots),
		"entry_funcs": set(r.EntryFuncs), "entry_values": set(r.EntryValues), "path_args": set(r.PathArgs), "verb_args": set(r.VerbArgs), "verb_arg_calls": set(r.VerbArgCalls),
		"route_head_calls": set(r.RouteHeadCalls), "mount_callers": set(r.MountCallers), "path_wrappers": set(r.PathWrappers),
		"scope_prefix_args": set(r.ScopePrefixArgs), "derive_calls": set(r.DeriveCalls), "own_prefix_calls": set(r.OwnPrefixCalls),
		"verb_path_calls": set(r.VerbPathCalls), "mount_wrappers": set(r.MountWrappers), "verbless_calls": set(r.VerblessCalls),
		"slashless_exts": set(r.SlashlessExts), "route_receivers": set(r.RouteReceivers), "include_calls": set(r.IncludeCalls), "replace_mounts": set(r.ReplaceMounts),
		"symbol_path_exts": set(r.SymbolPathExts), "prefix_head_calls": set(r.PrefixHeadCalls), "sub_router_ctors": set(r.SubRouterCtors), "router_ctors": set(r.RouterCtors), "type_marker_annots": set(r.TypeMarkerAnnots), "file_calls": set(r.FileCalls),
		"viewset_registers": set(r.ResourceTypes.Registers), "root_routers": set(r.ResourceTypes.RootRouters),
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

func lowerSet(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[strings.ToLower(x)] = true
	}
	return m
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

var (
	forTest     *Lexicon
	defaultOnce sync.Once
	defaultLx   *Lexicon
	defaultErr  error
)

// Default is the embedded lexicon. It panics only if the shipped file is
// broken, which the tests of this package catch.
func Default() *Lexicon {
	if forTest != nil {
		return forTest
	}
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

// Syntax returns the syntax of a family. The fallback family has the quotes and the reference separators of
// families_fallback; its comment openers are chosen per file.
func (lx *Lexicon) Syntax(family string) (Syntax, bool) {
	if family == FallbackFamily {
		return Syntax{Strings: lx.FamiliesFallback.Strings, RefSeparators: lx.FamiliesFallback.RefSeparators, WordQuotes: lx.FamiliesFallback.WordQuotes}, lx.FamiliesFallback.On()
	}
	s, ok := lx.FamiliesSyntax[family]
	return s, ok
}

// HasWord says w is one of the words.
func HasWord(words []string, w string) bool {
	for _, x := range words {
		if x == w {
			return true
		}
	}
	return false
}

// IsFuncKeyword, IsTypeKeyword and IsControlKeyword classify an identifier.
func (lx *Lexicon) IsFuncKeyword(s string) bool    { return lx.funcKw[s] }
func (lx *Lexicon) IsTypeKeyword(s string) bool    { return lx.typeKw[s] }
func (lx *Lexicon) IsControlKeyword(s string) bool { return lx.ctlKw[s] }

// IsBlockNonCall says a word before `{` opens a block that is not a call.
func (lx *Lexicon) IsBlockNonCall(s string) bool { return lx.blockNon[s] }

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

// TestName says a word of a name (a module, a function, an annotation) is one that marks test code: the
// words the test paths rows list as directories (`tests`, `spec`).
func (lx *Lexicon) TestName(word string) bool {
	l := strings.ToLower(word)
	for _, s := range lx.TestPaths.DirExact {
		if l == s {
			return true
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
	if !slices.Contains(t.DirSuffixNot, l) {
		for _, s := range t.DirSuffix {
			if strings.HasSuffix(l, s) {
				return true
			}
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

// VersionSegment describes a URI version segment.
type VersionSegment struct {
	Call         string   `yaml:"call"`
	TypeKey      string   `yaml:"type_key"`
	TypeValues   []string `yaml:"type_values"`
	PrefixKey    string   `yaml:"prefix_key"`
	DefaultKey   string   `yaml:"default_key"`
	TypeAnnotKey string   `yaml:"type_annot_key"`
	MethodAnnot  string   `yaml:"method_annot"`
	Framework    string   `yaml:"framework"`
	Exts         []string `yaml:"exts"`
	// Neutral are the version tokens that state "no version segment" (a controller that serves every version).
	Neutral []string `yaml:"neutral"`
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

// DescriptorMounts describes a servlet descriptor.
type DescriptorMounts struct {
	File             string   `yaml:"file"`
	Servlet          string   `yaml:"servlet"`
	Mapping          string   `yaml:"mapping"`
	Name             string   `yaml:"name"`
	Class            string   `yaml:"class"`
	Pattern          string   `yaml:"pattern"`
	Exts             []string `yaml:"exts"`
	Containers       []string `yaml:"containers"`
	ContainerMarkers []string `yaml:"container_markers"`
}

// ArchiveRoot describes where a web archive's context root is written.
type ArchiveRoot struct {
	File      string   `yaml:"file"`
	Element   string   `yaml:"element"`
	BuildFile string   `yaml:"build_file"`
	Packaging string   `yaml:"packaging"`
	FinalName string   `yaml:"final_name"`
	RootNames []string `yaml:"root_names"`
	Framework string   `yaml:"framework"`
}

// RegisteredFuncRow is a registration annotation of a function and the type annotations that make it count.
type RegisteredFuncRow struct {
	Annots  []string `yaml:"annots"`
	Holders []string `yaml:"holders"`
}

// ConfigDocRow says which files are application config documents and how their keys are read.
// Name and Profile are regular expressions over the file's base name; Format is "keys"
// (yaml and properties: dotted key paths) or "assign_lines" (a line `key = value` or `key: value`
// for each of AssignKeys, in a format with no document model).
type ConfigDocRow struct {
	Name       string   `yaml:"name"`
	Profile    string   `yaml:"profile"`
	Format     string   `yaml:"format"`
	AssignKeys []string `yaml:"assign_keys"`
	Framework  string   `yaml:"framework"`

	nameRe, profileRe *regexp.Regexp
}

// ConfigDocs is the concept "unit prefix sources: config documents": which files carry
// keys a prefix is read from, which key marks a document as profile-specific, and which
// build files say what a module depends on.
type ConfigDocs struct {
	Files []ConfigDocRow `yaml:"files"`
	// ProfileKeys: a document with one of these keys is specific to a profile (a default is
	// read from a document without one). ProfileKeyPrefix: a key `<prefix>name.rest` is the
	// `rest` key of profile `name`.
	ProfileKeys      []string `yaml:"profile_keys"`
	ProfileKeyPrefix string   `yaml:"profile_key_prefix"`
	// BuildFiles are the module build files whose text decides skip_if_build conditions.
	BuildFiles []string `yaml:"build_files"`
}

// Framework names the first config document row's convention (the label of a note about its placeholders).
func (c *ConfigDocs) Framework() string {
	if len(c.Files) > 0 {
		return c.Files[0].Framework
	}
	return "config"
}

// ConfigDocOf returns the row that reads a file (by base name), whether it is a profile
// document, and whether any row matches.
func (c *ConfigDocs) ConfigDocOf(base string) (row ConfigDocRow, profile, ok bool) {
	for _, r := range c.Files {
		if r.nameRe != nil && r.nameRe.MatchString(base) {
			return r, r.profileRe != nil && r.profileRe.MatchString(base), true
		}
	}
	return ConfigDocRow{}, false, false
}

// UnitPrefix is the routes.unit_prefix section.
type UnitPrefix struct {
	ConfigKeys       []ConfigKeyRow   `yaml:"config_keys"`
	Annots           []UnitAnnot      `yaml:"annots"`
	Calls            []UnitCall       `yaml:"calls"`
	VersionSegment   VersionSegment   `yaml:"version_segment"`
	Files            []UnitFile       `yaml:"files"`
	DescriptorMounts DescriptorMounts `yaml:"descriptor_mounts"`
	ArchiveRoot      ArchiveRoot      `yaml:"archive_root"`
	ConfigDocs       ConfigDocs       `yaml:"config_docs"`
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
	// InRegion: with no path of its own, the call serves the path of the mounting call it stands in
	// (`app.use("/gql", handler(...))`).
	InRegion bool `yaml:"in_region"`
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

// ViewsetActionArgs are the argument names of the decorator that adds a route to a resource type.
type ViewsetActionArgs struct {
	Detail     string   `yaml:"detail"`
	Verbs      string   `yaml:"verbs"`
	Path       string   `yaml:"path"`
	DetailTrue []string `yaml:"detail_true"`
}

// ResourceTypes is the convention of a type that serves a resource through named methods and is
// registered on a router under one prefix: the methods its base classes provide, the methods
// it defines, the decorator that adds a route, the routers that add a root route.
type ResourceTypes struct {
	Registers       []string                 `yaml:"registers"`
	Actions         map[string]ViewsetAction `yaml:"actions"`
	Bases           map[string][]string      `yaml:"bases"`
	DetailParam     string                   `yaml:"detail_param"`
	LookupKeys      []string                 `yaml:"lookup_keys"`
	ActionDecorator string                   `yaml:"action_decorator"`
	// ActionArgs name the arguments of the decorator: whether the route is on one item,
	// its verbs, its path segment; DetailTrue are the spellings of a true value.
	ActionArgs  ViewsetActionArgs `yaml:"action_args"`
	RootRouters []string          `yaml:"root_routers"`
	RootOff     string            `yaml:"root_off"`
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
	EngineExts  []string `yaml:"engine_exts"`
	MentionExts []string `yaml:"mention_exts"`
	// ProcessFiles: files by base name that name the files a process starts (a package manifest's scripts).
	ProcessFiles []string            `yaml:"process_files"`
	VerbWords    map[string][]string `yaml:"verb_words"`
	VerbAffixes  []string            `yaml:"verb_affixes"`
	VerbMethods  map[string][]string `yaml:"verb_methods"`
	PathAnnots   []string            `yaml:"path_annots"`
	PathArgs     []string            `yaml:"path_args"`
	VerbArgs     []string            `yaml:"verb_args"`
	EntryFuncs   []string            `yaml:"entry_funcs"`
	// EntryValues: module-level names a runtime reads by convention: no reference of the repository is needed (spec W10 D5).
	EntryValues     []string      `yaml:"entry_values"`
	VerbArgCalls    []string      `yaml:"verb_arg_calls"`
	RouteHeadCalls  []string      `yaml:"route_head_calls"`
	MountCallers    []string      `yaml:"mount_callers"`
	PathWrappers    []string      `yaml:"path_wrappers"`
	ScopePrefixArgs []string      `yaml:"scope_prefix_args"`
	RouteObjectKeys ObjectKeys    `yaml:"route_object_keys"`
	DeriveCalls     []string      `yaml:"derive_calls"`
	OwnPrefixCalls  []string      `yaml:"own_prefix_calls"`
	VerbPathCalls   []string      `yaml:"verb_path_calls"`
	MountWrappers   []string      `yaml:"mount_wrappers"`
	VerblessCalls   []string      `yaml:"verbless_calls"`
	SlashlessExts   []string      `yaml:"slashless_exts"`
	RouteReceivers  []string      `yaml:"route_receivers"`
	IncludeCalls    []string      `yaml:"include_calls"`
	ReplaceMounts   []string      `yaml:"replace_mounts"`
	ResourceTypes   ResourceTypes `yaml:"resource_types"`
	SymbolPathExts  []string      `yaml:"symbol_path_exts"`
	PrefixHeadCalls []string      `yaml:"prefix_head_calls"`
	SubRouterCtors  []string      `yaml:"sub_router_ctors"`
	RouterCtors     []string      `yaml:"router_ctors"`
	// TableAttrs name the attribute of a router object that is its route table (`include(router.urls)`).
	TableAttrs []string `yaml:"table_attrs"`
	// OperationMethods are "methods" that name an operation served through one endpoint, not a route.
	OperationMethods []string `yaml:"operation_methods"`
	// RegisteredFuncs: a function with one of Annots is read by the framework only inside a type
	// with one of Holders.
	RegisteredFuncs []RegisteredFuncRow `yaml:"registered_funcs"`
	// TypeMarkerAnnots are path annotations that only mark a type as a route holder (they register no route of their own).
	TypeMarkerAnnots []string `yaml:"type_marker_annots"`
	// DefaultDecls are the spellings of a declaration a module exports as its default function.
	DefaultDecls []string `yaml:"default_decls"`
	// ClassBaseSuffixes are cut off a class name that stands where a route prefix is expected.
	ClassBaseSuffixes []string          `yaml:"class_base_suffixes"`
	FileCalls         []string          `yaml:"file_calls"`
	Resources         []ResourceRow     `yaml:"resources"`
	ResourceBlocks    map[string]string `yaml:"resource_blocks"`
	ResourceFilters   ResourceFilters   `yaml:"resource_filters"`
	RouteFiles        []RouteFileRow    `yaml:"route_files"`
	PathTokens        []PathToken       `yaml:"path_tokens"`
	ModuleManifests   []ModuleManifest  `yaml:"module_manifests"`
	FilesystemRoutes  []FSRoute         `yaml:"filesystem_routes"`
	PathParamSyntax   ParamSyntax       `yaml:"path_param_syntax"`
	ImplicitRoutes    []ImplicitRoute   `yaml:"implicit_routes"`
	GraphQLEndpoint   struct {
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

// OperationMethod says a method word names an operation of a single endpoint (routes.operation_methods).
func (lx *Lexicon) OperationMethod(m string) bool {
	m = strings.ToUpper(strings.TrimSpace(m))
	for _, o := range lx.Routes.OperationMethods {
		if o == m {
			return true
		}
	}
	return false
}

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

// EngineExts lists the extensions the route engine reads, sorted.
func (lx *Lexicon) EngineExts() []string {
	var out []string
	for e := range lx.Routes.sets["engine_exts"] {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}

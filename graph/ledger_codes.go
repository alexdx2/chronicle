package graph

// Reason codes of the fact ledger (ledger.go). One constant per code, one line
// of meaning each. "W7-" is the spec the ledger belongs to; a code never changes
// meaning, a new meaning is a new code.
const (
	// Sanitize stage (headless): schema rules applied to the model's answer.
	CodeSanDepsOwned     = "W7-SAN-DEPS-OWNED"       // dependency / publishes_package of a manifest the deps pass owns
	CodeSanNotManifest   = "W7-SAN-NOT-MANIFEST"     // declares_service / dependency in a file that is no manifest
	CodeSanStaticAsset   = "W7-SAN-STATIC-ASSET"     // an endpoint that is a static asset path
	CodeSanAbsURLRewrite = "W7-SAN-ABS-URL"          // endpoint / calls_endpoint with an absolute URL becomes http_call
	CodeSanHandlerLoop   = "W7-SAN-HANDLER-LOOPBACK" // a call to a route the same file serves
	CodeSanTypeDecl      = "W7-SAN-TYPE-DECL"        // a fact about a name that is a type declaration of the file
	CodeSanInjectLower   = "W7-SAN-INJECT-LOWERCASE" // injects of a lower-case name
	CodeSanSelfMethod    = "W7-SAN-SELF-METHOD"      // calls_service whose target equals its method
	CodeSanCommented     = "W7-SAN-COMMENTED"        // the fact points only at commented-out code

	// Clean stage (the commit's cleaner, CleanModelFacts).
	CodeCleanNotObject   = "W7-CLEAN-NOT-OBJECT"   // an array element that is not a JSON object
	CodeCleanWrapperDeep = "W7-CLEAN-WRAPPER-DEEP" // candidate wrappers nested past the bound
	CodeCleanRejected    = "W7-CLEAN-REJECTED"     // a candidate the model itself rejected
	CodeCleanKind        = "W7-CLEAN-KIND"         // a kind that is neither a schema kind nor an alias
	CodeCleanFieldType   = "W7-CLEAN-FIELD-TYPE"   // a field of a JSON type Fact cannot decode
	CodeCleanTwoTargets  = "W7-CLEAN-TWO-TARGETS"  // two different targets in one fact
	CodeCleanStaticAsset = "W7-CLEAN-STATIC-ASSET" // an endpoint that is a static asset path

	// Merge stage: parser facts and model facts.
	CodeMergeASTDup   = "W7-MERGE-AST-DUP"   // a parser fact the model also stated; the model's fact stands, marked ast+llm
	CodeMergeASTAdded = "W7-MERGE-AST-ADDED" // a parser fact the model did not state, added to the answer

	// Precision stage (the resolver's precision pass).
	CodeEpFileNotServer        = "W7-EP-FILE-NOT-SERVER"       // endpoint in a test/fixture/spec/declarative-client file
	CodeEpGRPCNoServer         = "W7-EP-GRPC-NO-SERVER"        // gRPC endpoint in a file with no server registration
	CodeEpGRPCKey              = "W7-EP-GRPC-KEY"              // gRPC key the .proto does not declare
	CodeEpGRPCRespelled        = "W7-EP-GRPC-RESPELLED"        // gRPC key respelled as the .proto declares it
	CodeEpNoServerEvidence     = "W7-EP-NO-SERVER-EVIDENCE"    // no server route evidence in the file
	CodeEpPathHygiene          = "W7-EP-PATH-HYGIENE"          // path that is no route (a URL, a file, a placeholder)
	CodeEpPathRespelled        = "W7-EP-PATH-RESPELLED"        // path respelled by the hygiene rules
	CodeEpBrokenPath           = "W7-EP-BROKEN-PATH"           // path with an unresolved piece of the program
	CodeEpNameAsPath           = "W7-EP-NAME-AS-PATH"          // the path is a name the file does not use as a route
	CodeEpConstUnresolved      = "W7-EP-CONST-UNRESOLVED"      // a constant in the path defined nowhere
	CodeEpConstResolved        = "W7-EP-CONST-RESOLVED"        // a constant in the path replaced by its value
	CodeRouteDrop              = "W7-ROUTE-DROP"               // a route collector showed the fact to be no route
	CodePrefixApplied          = "W7-PREFIX-APPLIED"           // a route prefix joined to the endpoint path
	CodePrefixRefused          = "W7-PREFIX-REFUSED"           // a route prefix not applied (would put a program variable in the path)
	CodeChRenameDrop           = "W7-CH-RENAME-DROP"           // channel a rename table says is no channel
	CodeChRenamed              = "W7-CH-RENAMED"               // channel renamed by the table
	CodeChSettingsAttr         = "W7-CH-SETTINGS-ATTR"         // channel name that is a settings attribute nothing defines
	CodeChMessageType          = "W7-CH-MESSAGE-TYPE"          // channel name that is a message type
	CodeModelNotPersisted      = "W7-MODEL-NOT-PERSISTED"      // a model class that persists nothing
	CodeProducerUnknownChannel = "W7-PRODUCER-UNKNOWN-CHANNEL" // a parser-only producer call in a file that proves no channel
	CodeProducerTestPath       = "W7-PRODUCER-TEST-PATH"       // a producer call in a test, mock, fixture or stub file (also a standing PUBLISHES_TOPIC row of the parser re-judged under the current pack)
	CodeProducerNotRestated    = "W7-PRODUCER-NOT-RESTATED"    // a standing parser PUBLISHES_TOPIC row of a file the current structural reading yields no producer call of that topic for

	// Inject stage: facts the deterministic passes add or fail to add.
	CodeAddRoute          = "W7-ADD-ROUTE"            // an endpoint fact added from route declarations
	CodeAddCall           = "W7-ADD-CALL"             // a call fact added from config, declarations or routing
	CodeAddChannel        = "W7-ADD-CHANNEL"          // a channel fact added from a binding
	CodeAddOther          = "W7-ADD-OTHER"            // another config-origin fact added
	CodeAddFileNotScanned = "W7-ADD-FILE-NOT-SCANNED" // a deterministic fact not added: the model has no reading of its file
	CodeAddGQLAmbiguous   = "W7-ADD-GQL-AMBIGUOUS"    // a use of a GraphQL operation name that several documents define with different root fields: no call added

	// Resolve stage (resolveOneFact).
	CodeEvidenceRejected       = "W7-EVIDENCE-REJECTED"          // the fact's assertion is not in its file: the edge is written inactive
	CodeKept                   = "W7-KEPT"                       // the fact wrote rows
	CodeNoNewRows              = "W7-NO-NEW-ROWS"                // the fact wrote nothing new: it restated rows already there
	CodeFileNodeFold           = "W7-FILE-NODE-FOLD"             // two code nodes stand for one real source file
	CodeFilePathResolved       = "W7-FILE-PATH-RESOLVED"         // an omitted source suffix was recovered
	CodeFilePathAmbiguous      = "W7-FILE-PATH-AMBIGUOUS"        // several real source files match a stored path
	CodeFilePathMissing        = "W7-FILE-PATH-MISSING"          // no real source file matches a stored path
	CodeEvidencePathRepaired   = "W7-EVIDENCE-PATH-REPAIRED"     // a legacy structural row stood at an extension-less path of a file in scope: closed, and the real file is read again
	CodeEvidencePathMissing    = "W7-EVIDENCE-PATH-MISSING"      // a legacy structural row stood at a path that is no file of the commit and names none (or several): closed
	CodeEvidencePathOutOfScope = "W7-EVIDENCE-PATH-OUT-OF-SCOPE" // a legacy structural row stood at the extension-less path of a file the domain's scope excludes: closed, no reading owed
	CodeFileNodeRedirect       = "W7-FILE-NODE-REDIRECT"         // a reference used a folded file key
	CodeFileNodeRekeyed        = "W7-FILE-NODE-REKEYED"          // a code node of a source file moved to another key; the old key is an alias of the node
	CodeFileEdgeSelfLoop       = "W7-FILE-EDGE-SELF-LOOP"        // a relationship between two twin nodes of one file became a loop on the keeper: closed
	CodeOrphanReferenced       = "W7-ORPHAN-REFERENCED"          // an endpoint or topic that only a creation row and edges without live evidence stand behind: it goes stale with the flow it triggered
	CodeProducesLocalSkipped   = "W7-PRODUCES-LOCAL-SKIPPED"     // a produces fact whose channel is local (in-process emitter, socket): no topic, no edge
	CodeConsumesLocalSkipped   = "W7-CONSUMES-LOCAL-SKIPPED"     // a consumes fact whose channel is local: no topic, no edge
	CodeStructuralOutOfScope   = "W7-STRUCTURAL-OUT-OF-SCOPE"    // a file the domain's scan scope excludes: the structural phase states nothing for it and retires what it stated
	CodeStructuralUnsupported  = "W7-STRUCTURAL-UNSUPPORTED"     // a file the structural extractor does not read: no reading is owed for it and what it once stated is retired
	CodeSkipUncoded            = "W7-SKIP-UNCODED"               // a resolver branch returned without a write or a reason; Detail names the branch
	CodeKindUnknown            = "W7-KIND-UNKNOWN"               // a fact kind the resolver has no case for
	CodeUnresolved             = "W7-UNRESOLVED"                 // an UnresolvedRef without a code of its own
	CodeDetUnresolved          = "W7-DET-UNRESOLVED"             // deterministic resolve: no unique target for the name
	CodeImportUntracked        = "W7-IMPORT-UNTRACKED"           // an import of infrastructure or architectural dependency
	CodeImportNonCode          = "W7-IMPORT-NON-CODE"            // an import of an asset
	CodeDepDevSection          = "W7-DEP-DEV-SECTION"            // dependency in a dev-like section while include_dev_deps is off
	CodeDepInfrastructure      = "W7-DEP-INFRASTRUCTURE"         // dependency classified as infrastructure noise
	CodeCallNoObject           = "W7-CALL-NO-OBJECT"             // deterministic call fact with no callee object
	CodeFactNoTarget           = "W7-FACT-NO-TARGET"             // a fact that names no source or no target
	CodeProvidesNotModule      = "W7-PROVIDES-NOT-MODULE"        // provides from a file that is not a module
	CodeSelfContains           = "W7-SELF-CONTAINS"              // a provides that would make a node contain itself
	CodeInjectsPlumbing        = "W7-INJECTS-PLUMBING"           // injects of a framework plumbing token
	CodeInjectsNotClass        = "W7-INJECTS-NOT-CLASS"          // injects of a name that is no plausible class
	CodeParentSelf             = "W7-PARENT-SELF"                // a file declared as its own parent
	CodeCallNotCallSite        = "W7-CALL-NOT-CALL-SITE"         // a call in a test, fixture, mock or config file
	CodeCallNotPeer            = "W7-CALL-NOT-PEER"              // the call target names no network peer
	CodeCallGQLOperation       = "W7-CALL-GQL-OPERATION"         // a calls_service target that names a GraphQL operation of the repository
	CodeCallTemplateHost       = "W7-CALL-TEMPLATE-HOST"         // a variable with text glued to it stands as the host
	CodeCallConfigUnresolved   = "W7-CALL-CONFIG-UNRESOLVED"     // an address that is a config key or symbol with no value
	CodeCallNotQueueable       = "W7-CALL-NOT-QUEUEABLE"         // a path with no host that cannot name an endpoint (template, instance value)
	CodeCallViaEntry           = "W7-CALL-VIA-ENTRY"             // a page's relative call: already an edge to the service that serves the page
	CodeAnchorComment          = "W7-ANCHOR-COMMENT"             // the line cited as the call site is a comment; the anchor moved to live code or was cleared
	CodeCallForeignEndpoint    = "W7-CALL-FOREIGN-ENDPOINT"      // the endpoint exists under another service's name

	// Value resolver (values.go).
	CodeValAmbiguous   = "W7-VAL-AMBIGUOUS"    // a name bound to different values: unknown, never guessed
	CodeValDepth       = "W7-VAL-DEPTH"        // the value follows more definitions than the depth cap
	CodeValCycle       = "W7-VAL-CYCLE"        // a definition that is defined in terms of itself
	CodeValUnknownName = "W7-VAL-UNKNOWN-NAME" // a name defined nowhere the resolver reads
	CodeValKeyName     = "W7-VAL-KEY-NAME"     // a config key's own name is not its value
	CodeValResolved    = "W7-VAL-RESOLVED"     // a target the model wrote as an expression, read from the code
	CodeValHostPattern = "W7-VAL-HOST-PATTERN" // a computed host kept as a pattern named by its literal suffix
	CodeCallLink       = "W7-CALL-LINK"        // an address built and handed to a redirect, a link or a URL object: never requested
	CodeCallBaseOnly   = "W7-CALL-BASE-ONLY"   // an address that only gives a client its base: no sink sends to it
	CodeCallNoSink     = "W7-CALL-NO-SINK"     // a claim about a call no request sink of the file sends
	CodeCallPartial    = "W7-CALL-PARTIAL"     // a call whose path has an unknown piece: the edge stands, the pattern is in metadata

	// Link stage (linkPendingCalls).
	CodeLinkOwnEndpoint = "W7-LINK-OWN-ENDPOINT" // the call became CALLS_ENDPOINT to an endpoint of this repository
	CodeLinkGateway     = "W7-LINK-GATEWAY"      // the call became CALLS_ENDPOINT to a gateway route
	CodeLinkOutbound    = "W7-LINK-OUTBOUND"     // the call became CALLS_ENDPOINT to a boundary endpoint
	CodeLinkNoNode      = "W7-LINK-NO-NODE"      // the boundary endpoint node could not be made
)

// Routes from sites (routes.go; spec W7 B4).
const (
	CodeRouteNoSite     = "W7-EP-NO-SITE"          // an endpoint claim no registration site of its file backs
	CodeRouteUnmounted  = "W7-EP-UNMOUNTED"        // an endpoint claim whose only sites live in a sub-router nothing mounts: it serves nothing
	CodeRouteComposed   = "W7-EP-COMPOSED"         // a claim matched to a site: the path is the one composed from unit prefixes, mounts and scopes
	CodeEpGQLField      = "W7-EP-GQL-FIELD"        // a model endpoint claim the file's own code-first GraphQL declaration replaces
	CodeRouteOperation  = "W7-EP-OPERATION"        // an endpoint claim whose method names an operation served through one endpoint (a query, a mutation): no route
	CodeRouteDocumented = "W7-EP-DOCUMENTED"       // an endpoint claim of a file that registers nothing, whose path is the tail of a route the code serves
	CodeRouteVerbless   = "W7-EP-VERBLESS-SKIPPED" // a site that states no verb: left to the model
)

// Sources the scan did not read in full (a limit of the lexicon's source_limits).
const (
	CodeSkipOversize    = "W7-SKIP-OVERSIZE"     // a source file over the size limit: not read by the code index, the route model or the call pass
	CodeSkipMinified    = "W7-SKIP-MINIFIED"     // a bundled or generated file (a very long line, or very dense text): not lexed
	CodeSourceTruncated = "W7-SKIP-TRUNCATED"    // a file read only up to the read limit: what follows is not seen
	CodeSummaryCapped   = "W7-SUMMARY-TRUNCATED" // the callers of a pass-through wrapper beyond the safety bound: each is a row of its own
)

// Deploy bindings (bindings.go; spec W7 B5).
const (
	CodeBindAdd          = "W7-BIND-ADD"           // a deploy binding became a BINDS_ADDRESS edge (one row per binding)
	CodeBindNoTarget     = "W7-BIND-NO-TARGET"     // a binding whose address names no unit or host: no edge
	CodeBindSelf         = "W7-BIND-SELF"          // a binding of a unit to itself: no edge
	CodeBindUntrackedEnv = "W7-BIND-UNTRACKED-ENV" // a .env that exists on disk but is not in scope (untracked): its values are not read
)

// W13b part 2: deployment units carry their names, every address value is a binding (address contract, role "unit"; Amendment 2).
const (
	CodeUnitAdd              = "W13-UNIT-ADD"               // a unit a deployment document declares has its node and a record (names, image, build context, ports) at its declaration
	CodeUnitNoNode           = "W13-UNIT-NO-NODE"           // a declared unit whose node could not be made: no record
	CodeBindTableAdd         = "W13-BIND-TABLE-ADD"         // a row of an address table (an env file, a config-map style block) that names no unit became a binding; its source is the node of the document
	CodeBindOwnAdd           = "W13-BIND-OWN-ADD"           // a value the repository's own configuration or a default in its code gives a name became a binding of the service that owns the file
	CodeBindNoOwner          = "W13-BIND-NO-OWNER"          // a value of the repository's own configuration or code that no service owns: no binding
	CodeBindOwnerSeveral     = "W13-BIND-OWNER-SEVERAL"     // the file is owned by several services alike: no binding, a guess would name the wrong one
	CodeBindOwnSeen          = "W13-BIND-OWN-SEEN"          // a configuration value a deployment document of the same file also gives the same name: written once, as the document's row
	CodeBindNotRead          = "W13-BIND-NOT-READ"          // a value a document of the repository gives a name, and no code of the repository reads the document (named, key and environment ways looked for): no binding
	CodeBindExample          = "W13-BIND-EXAMPLE"           // a value of a file whose name says it is an example or a template: such a file is never read as configuration, no binding
	CodeBindEnvAmbiguous     = "W13-BIND-ENV-AMBIGUOUS"     // the file name holds two different environment names: the row is filed under base, never a guess
	CodeBindTableNamed       = "W13-BIND-TABLE-NAMED"       // a config map no workload references, named for exactly one declared unit: its rows are that unit's, as if a workload had referenced it
	CodeBindDefaultBeside    = "W13-BIND-DEFAULT-BESIDE"    // a default found beside a read in one statement: the one name read and the one address literal of the statement (E1b); the resolver told nothing of it
	CodeBindDefaultAmbiguous = "W13-BIND-DEFAULT-AMBIGUOUS" // a statement with a read and an address literal that has two reads or two address literals: no row, counted
	CodeBindAsName           = "W13-BIND-AS-NAME"           // a name the code keeps a read's value under (the field or constant it is assigned to): listed in the `as` of the read's row, no row of its own
)

// Round W8: routes, calls and channels read from structure and data flow (spec W8).
const (
	CodeMountAmbiguous   = "W8-MOUNT-AMBIGUOUS"      // a mount whose prefix is two different paths, or a type with several prefix members: no prefix applied
	CodePrefixEnvAmbig   = "W8-PREFIX-ENV-AMBIGUOUS" // a prefix read from an environment variable that has several different values: none applied
	CodeEpUnreached      = "W8-EP-UNREACHED"         // an endpoint claim matched to a site no root reaches through mounts and calls: it serves nothing
	CodeReachNoRoot      = "W8-REACH-NO-ROOT"        // a unit with registration sites and no root: everything stays served
	CodeEpClaimPrefix    = "W8-EP-CLAIM-PREFIX"      // a claim whose path is longer than the composed one by segments the code shows: the claim's path stands
	CodeEpDocOnly        = "W8-EP-DOC-ONLY"          // an endpoint claim from a document, in a unit whose code registers routes: it only confirms a route
	CodeCallFlowSink     = "W8-CALL-FLOW-SINK"       // a call of code outside the repository that receives an address and whose result is used: a request sink
	CodeValNoEntry       = "W8-VAL-NO-ENTRY"         // a table indexed by a key it has no entry for: the address is unknown
	CodeDeadBranch       = "W8-DEAD-BRANCH"          // code after an early exit guarded by a constant, or the body of a constant-false branch: no call or route is read there
	CodeCallReanchor     = "W8-CALL-REANCHOR"        // a model call claim made on the declaration of a client value moved to the calls made on that value
	CodeCallDeclOnly     = "W8-CALL-DECL-ONLY"       // a model call claim on the declaration of a client value that makes no call: dropped
	CodeCallForward      = "W8-CALL-FORWARD"         // a route handler passes its request to a sink whose address ends with a value read from it: a forwarded request (ANY or the route's verbs, path + /*)
	CodeCallForwardNamed = "W8-CALL-FORWARD-NAMED"   // a handler's call whose address ends with the read of a named parameter of its route: an ordinary call, not a forwarded request
	CodeCallFlowNotHTTP  = "W8-CALL-FLOW-NOT-HTTP"   // a call of code outside the repository that receives a value that is no http(s) address (a connection string, a name nothing binds): no request
	CodeChannelNoSite    = "W8-CH-NO-SITE"           // a channel claim whose name is no argument of a call of its file (or only of a call on a route handler's request or response)
	CodeChannelExpr      = "W8-CH-EXPR"              // a channel claim whose name is a call expression, not a name
)

// Round W9: structure decides before vocabulary (spec W9).
const (
	CodeMountDup        = "W9-MOUNT-DUP"         // one call read by two readers made two mounts of one target: the one without a prefix (or the lexicon's, on a tie) is dropped
	CodeAddOutOfScope   = "W9-ADD-OUT-OF-SCOPE"  // a site the engine composed and reached, in a file the profile scope excluded: added
	CodeReachUnsure     = "W9-REACH-UNSURE"      // an imperative scope no root reaches, while a call of its name in the repository did not resolve: it stays served, unprefixed
	CodeCallDeadUse     = "W9-CALL-DEAD-USE"     // a call claim anchored where an address is built, when every use of the address sits in a dead range
	CodeCallWrapperLine = "W9-CALL-WRAPPER-LINE" // a claim anchored at a pass-through wrapper's own sink line, whose target is a parameter: dropped, the callers carry the fact
	CodeCallUnreached   = "W9-CALL-UNREACHED"    // a call site inside a method nothing reaches: no fact
	CodeChUnreached     = "W9-CH-UNREACHED"      // a channel site inside a method nothing reaches: no fact
	CodeChNoSite        = "W9-CH-NO-SITE"        // a channel claim whose name is passed to no call on an imported value
	CodeChUnsure        = "W9-CH-UNSURE"         // a channel claim kept although the origin of the receiver of the call that passes the name could not be determined
	CodeChRepoReceiver  = "W9-CH-REPO-RECEIVER"  // a channel claim whose receiver is built from a repository type or a builtin and handed to no imported call
)

// Round W9, review fixes: every skip of the engines writes a row.
const (
	CodeAdmitFile    = "W9-ADMIT-FILE"     // a file no extension lists is read as source: its content names a family (a shebang, a load of a repository file, a load of it)
	CodeAdmitSkip    = "W9-ADMIT-SKIP"     // a file no extension lists is not read as source: its shebang names an interpreter the lexicon does not list
	CodeScopeNotSite = "W9-SCOPE-NOT-SITE" // a registrar the vocabulary read as a leaf site is a scope: its argument holds routes
	CodeUnitCallSkip = "W9-UNIT-CALL-SKIP" // a call the lexicon names as an application-wide prefix is no such prefix here: it builds a value, takes a function or mounts a declaration
)

// Round W10: claims anchored in the code, one path evaluator, reachability from the entry points (spec W10).
const (
	CodeEpAnchored      = "W10-EP-ANCHORED"        // a model endpoint claim in a file with no site: its anchor is written in the file and the holder is reached
	CodeEpPrefixAsRoute = "W10-EP-PREFIX-AS-ROUTE" // an ANY claim whose path is a strict prefix of another endpoint of its unit: it names a mount
	CodeSiteCatchAll    = "W10-SITE-CATCH-ALL"     // a chain whose prefix link is followed by a handler link with no path: ANY prefix/*
	CodePathUnresolved  = "W10-PATH-UNRESOLVED"    // a path expression has a part nothing fixes: the path stops there
	CodeCallVerbArg     = "W10-CALL-VERB-ARG"      // a string argument whose value is a verb word is the method of a wrapper, never the address
	CodeCallCtorSink    = "W10-CALL-CTOR-SINK"     // the configured address passed to a constructor whose type has a sink in the repository: no call of its own
)

// Round W11: mount facts verified against the code, channels named by routing key (spec W11 B2-B4).
const (
	CodeMountVerified     = "W11-MOUNT-VERIFIED"        // a model mount fact the code shows: applied as a mount of the route model
	CodeMountConfirmed    = "W11-MOUNT-CONFIRMED"       // a mount fact the engine already composes with the same prefix: nothing to add
	CodeMountPrefixFilled = "W11-MOUNT-PREFIX-FILLED"   // a code mount whose prefix did not resolve takes the prefix the fact shows
	CodeMountTrimmed      = "W11-MOUNT-TRIMMED"         // a mount fact with an unshown front part: only the part the code shows is applied
	CodeMountConflict     = "W11-MOUNT-CONFLICT"        // a mount fact against a code mount with another prefix: the engine wins
	CodeMountUnverified   = "W11-MOUNT-UNVERIFIED"      // a mount fact the code does not show; detail is path, child or empty child
	CodeMountUnreached    = "W11-MOUNT-UNREACHED"       // a mount fact on a line no entry point reaches
	CodeMountChildAmbig   = "W11-MOUNT-CHILD-AMBIGUOUS" // a mount fact whose child name is declared in several places
	CodeMountFileClass    = "W11-MOUNT-FILE-CLASS"      // a mount fact in a test, mock, fixture, document, declarative client or page-router file
	CodePrefixVerified    = "W11-PREFIX-VERIFIED"       // a service prefix the code shows: applied to the unit
	CodePrefixUnverified  = "W11-PREFIX-UNVERIFIED"     // a service prefix the code does not show
	CodePrefixConflict    = "W11-PREFIX-CONFLICT"       // a service prefix against another prefix of the unit: none from the model
	CodeJoinContained     = "W11-JOIN-CONTAINED"        // a claim that already carries the chain of its holder keeps its path
	CodeChRoutingKey      = "W11-CH-ROUTING-KEY"        // a channel claimed under an exchange or queue name is named by the routing key the call passes
	CodeChKeyWildcard     = "W11-CH-KEY-WILDCARD"       // a routing key made only of wildcard segments: the claimed name stays
	CodeChKeyUnresolved   = "W11-CH-KEY-UNRESOLVED"     // a routing key argument no value resolves: the claimed name stays
	CodeChKeyNoRole       = "W11-CH-KEY-NO-ROLE"        // a call with a name-like argument that is no routing key: the claimed name stays
)

// Round W12: mount facts in any file, found without a line, written as the code writes them (spec W12 B2-B4).
const (
	CodeMountLineFound     = "W12-MOUNT-LINE-FOUND"      // a mount fact with no line (or a line off its statement): the one statement of the file that shows the child and the path text is the fact's line
	CodeMountLineAmbiguous = "W12-MOUNT-LINE-AMBIGUOUS"  // a mount fact with no usable line that two or more statements of the file fit: dropped
	CodeMountRefResolved   = "W12-MOUNT-REF-RESOLVED"    // a mount target written as an expression or a name: every reference resolved to a path, the mount is applied with the resolved path
	CodeMountRefPartial    = "W12-MOUNT-REF-PARTIAL"     // a mount target whose code expression has references nothing resolves, all of them in front of the path: the mount keeps the part the code shows, no value is invented
	CodeMountLineTooMany   = "W12-MOUNT-LINE-TOO-MANY"   // a mount fact with no usable line in a file with more candidate statements than the search tests: dropped, nothing is guessed
	CodeKeyReadVerified    = "W12-KEY-READ-VERIFIED"     // a key fact whose statement writes the key as a string literal and the target as its literal default: the assigned value is known to the resolver, nothing is applied as a unit prefix
	CodeMountReachAmbig    = "W12-MOUNT-REACH-AMBIGUOUS" // a mount fact inside `name(..) { }` of a file read with the fallback syntax: with no declaration word the shape is a block call or a declaration, and no call of the name shows which: dropped
)

// Round W12f: fixes of the final review of W12.
const (
	CodeArgSiteUnevidenced = "W12-ARG-SITE-UNEVIDENCED" // a registration whose router is its first argument and nothing shows that argument to be a router (no site on it, no mount, no model claim on the statement): no route, and the statement stays what the calls pass reads it as
	CodePrefixUnwitnessed  = "W12-PREFIX-UNWITNESSED"   // a mount fact whose target flows into the app as a value, with no second witness of a route under that prefix (a model endpoint written with it, a path literal elsewhere in the repository): nothing is applied as a unit prefix
	CodeMountLineNotFound  = "W12-MOUNT-LINE-NOT-FOUND" // a mount fact with no usable line in a file of a known family: no statement of the file shows what the fact names (the child word, the path text or the key); detail says which
	CodeKeyDefaultTwo      = "W12-KEY-DEFAULT-TWO"      // a key fact whose statement holds two string literals next to the key: no default is chosen, the detail names both
)

// Round W13: a call is a record with fields (address contract v1).
const (
	CodeCallUnboundBase   = "W13-CALL-UNBOUND-BASE"   // a call whose base address is a name nothing in the repository gives a value, written with a literal path: kept as a reference (the caller's statement "I request METHOD path") with the name in the record's via
	CodeCallRefOwnKey     = "W13-CALL-REF-OWN-KEY"    // a reference with no addressee (the call writes a path only) whose key is an endpoint this repository exposes: the call's base is not this repository, so it names no endpoint of it; no reference, no edge (a reference with an addressee never has such a key, W13b part 1b)
	CodeCallCtorBase      = "W13-CALL-CTOR-BASE"      // the base of a client (or an address) a type receives through its constructor was read at the place the type is constructed: one site, or several that write the same expression; the detail names the site
	CodeCallCtorAmbiguous = "W13-CALL-CTOR-AMBIGUOUS" // the type is constructed with different base expressions (or one nobody could read): the call has no base from there, and no guess stands in
	CodeCallBaseSeveral   = "W13-CALL-BASE-SEVERAL"   // a file writes more than one base expression and the receiver of the call could not be followed to one: the file's base is not given to the call
	CodeCallEntryTied     = "W13-CALL-ENTRY-TIED"     // an address was looked up in the config table by its host and two or more entries still qualified (same host, same port, a symbol of each in the file, none on the call's own lines): none is taken, the call has no via for its base; the detail names the entries
)

// Round W13b part 3: an endpoint says what it knows about its own path (address contract v1, role "endpoint").
// A piece of the path in front of the route site that nobody could resolve is carried to the record as unknown
// (base_complete false); the node's name and key are what the resolved pieces make, as before.
const (
	CodeBaseMountOpen     = "W13-BASE-MOUNT-OPEN"     // the prefix of a mount on the way from the route site to a server root is an expression nothing resolves: the node keeps the path the resolved pieces make, the record says the front part is incomplete; the detail names the expression
	CodeBaseScopeOpen     = "W13-BASE-SCOPE-OPEN"     // the own prefix of a scope on the way to the root is an expression nothing resolves: same outcome as a mount prefix
	CodeBaseChainOpen     = "W13-BASE-CHAIN-OPEN"     // the chain from the route site could not be followed to a root (too deep, or a scope the model does not know): the record says the front part is incomplete
	CodeBaseUnitOpen      = "W13-BASE-UNIT-OPEN"      // a unit-wide prefix (context path, global prefix, application path) is configured by an expression the repository's values do not give: the record says the front part is incomplete, the path has no prefix of that layer
	CodeBaseUnitAmbiguous = "W13-BASE-UNIT-AMBIGUOUS" // two different unit-wide prefixes of one layer apply to the file alike: none is applied (as before), the record says the front part is incomplete
)

// IsVocabularyGap flags possible missing vocabulary for manual assessment.
// A dropped claim alone cannot establish that the model was right.
func IsVocabularyGap(code string) bool {
	switch code {
	case CodeRouteNoSite, CodeEpNoServerEvidence, CodeCallNoSink:
		return true
	}
	return false
}

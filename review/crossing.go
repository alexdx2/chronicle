package review

// Crossing is one use of something on the other side of a repository border:
// a call to an endpoint, a publish or a subscription.
type Crossing struct {
	From   string // repository of the calling code
	Caller string // node key of the calling code
	File   string // file of the use, relative to From; "" when the graph has none
	Line   int    // 0 when the graph has no line
	Edge   string // CALLS_ENDPOINT, PUBLISHES_TOPIC, ...
	Target string // the target as the calling side names it: "GET /orders/:id"
	// Host is the literal address the call is sent to, or the name the address
	// is read from; "" when the code states neither.
	Host string
	To   string // repository that serves it, "" when none was found
	Key  string // node key in To
	// MayBe are the repositories that have an endpoint of this method and path
	// while nothing in the call says it is theirs. Only for an unserved call.
	MayBe []string
}

// Crossings are the uses that leave or enter the reviewed repository.
type Crossings struct {
	Out      []Crossing // the reviewed repository uses another one
	In       []Crossing // another repository uses the reviewed one
	Unserved []Crossing // the reviewed repository calls what no loaded repository serves
	Imports  []PackageImport
}

// PackageImport is one name another repository imports from a package.
type PackageImport struct {
	Repo, Package, Symbol string
	File                  string
	Line                  int
}

// CrossingQuerier is an ImpactQuerier that knows other repositories. A querier
// over one repository does not implement it: a review of one repository says
// nothing about who else uses an endpoint.
type CrossingQuerier interface {
	Crossings() (*Crossings, error)
}

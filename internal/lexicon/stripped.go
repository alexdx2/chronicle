package lexicon

import "github.com/alexdx2/chronicle-core/scan/builtin"

// Stripped is the shipped lexicon with every callee-name list of the routes and calls
// sections emptied (spec W8 A.2): the generality proof of a mechanism. A route or call
// test that gives the same answer under Default and under Stripped does not depend on a
// word of a framework. Verb words, URL/method keys, link sinks, base setters, transparent
// calls, the families and the syntax stay.
func Stripped() *Lexicon {
	lx, err := Parse(builtin.LexiconYAML)
	if err != nil {
		panic(err)
	}
	r := &lx.Routes
	r.MountCallers, r.ScopePrefixArgs, r.RouterCtors, r.SubRouterCtors = nil, nil, nil, nil
	r.PrefixHeadCalls, r.RouteHeadCalls, r.DeriveCalls, r.OwnPrefixCalls = nil, nil, nil, nil
	r.MountWrappers, r.PathWrappers, r.IncludeCalls, r.ReplaceMounts = nil, nil, nil, nil
	r.RouteReceivers, r.VerblessCalls, r.VerbArgCalls, r.VerbPathCalls = nil, nil, nil, nil
	r.UnitPrefix.Calls = nil
	lx.Calls.RequestSinks = nil
	lx.buildSets()
	return lx
}

// UseForTest makes Default return lx until the returned function runs. Tests only: it is
// process-wide state, so a test that uses it must not run in parallel.
func UseForTest(lx *Lexicon) (restore func()) {
	prev := forTest
	forTest = lx
	return func() { forTest = prev }
}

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
	lx.Channels.Positional = nil // the role words and the wildcards stay: they are the structure of a key
	lx.buildSets()
	return lx
}

// WithChannelRows returns lx with rows appended to channels.positional (a test adds the row of an invented client).
func WithChannelRows(lx *Lexicon, rows ...PositionalRow) *Lexicon {
	cp := *lx
	cp.Channels.Positional = append(append([]PositionalRow{}, lx.Channels.Positional...), rows...)
	return &cp
}

// Poisoned is the shipped lexicon with each given word appended to every callee-name list of
// the routes section that Stripped empties, and to calls.request_sinks (spec W9 F0). A route or
// call test that gives the same answer under Default, Stripped and Poisoned(<its invented callee
// names>) lets the structure of the code decide before the vocabulary does: a word that is
// present but means something else must not change what the data-flow mechanisms read.
func Poisoned(words ...string) *Lexicon {
	lx, err := Parse(builtin.LexiconYAML)
	if err != nil {
		panic(err)
	}
	r := &lx.Routes
	for _, l := range []*[]string{&r.MountCallers, &r.ScopePrefixArgs, &r.RouterCtors, &r.SubRouterCtors,
		&r.PrefixHeadCalls, &r.RouteHeadCalls, &r.DeriveCalls, &r.OwnPrefixCalls,
		&r.MountWrappers, &r.PathWrappers, &r.IncludeCalls, &r.ReplaceMounts,
		&r.RouteReceivers, &r.VerblessCalls, &r.VerbArgCalls, &r.VerbPathCalls} {
		*l = append(append([]string{}, *l...), words...)
	}
	for _, w := range words {
		r.UnitPrefix.Calls = append(r.UnitPrefix.Calls, UnitCall{Name: w})
	}
	lx.Calls.RequestSinks = append(lx.Calls.RequestSinks, SinkRow{Names: append([]string{}, words...), Default: "GET"})
	for _, w := range words {
		lx.Channels.Positional = append(lx.Channels.Positional, PositionalRow{Callee: w, Key: "next"})
	}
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

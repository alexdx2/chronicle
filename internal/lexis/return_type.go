package lexis

// Return types written after a parameter list: `(a: string): { url: string } | null {`. The braces of an
// object type there are no body: read as one, they end the function on its own header line and leave the
// real body outside any function.

// returnTypes finds every `) : <type>` that is followed by a body (`{`) or an arrow (`=>`). It remembers, per
// token that ends such a type, the parenthesis the type belongs to, and marks the braces inside the type.
func (s *structure) returnTypes() {
	s.retOf, s.typeBrace = map[int]int{}, map[int]bool{}
	for cl := range s.t {
		if !s.is(cl, ")") || !s.is(cl+1, ":") || s.match[cl] < 0 {
			continue
		}
		end := s.typeEnd(cl+2, 0)
		if end < 0 || !s.is(end, "{") && !s.is(end, "=>") {
			continue
		}
		s.retOf[end] = cl
		for k := cl + 2; k < end; k++ {
			if s.is(k, "{") {
				s.typeBrace[k] = true
			}
		}
	}
}

// maxTypeDepth bounds the nesting of type arguments typeEnd follows.
const maxTypeDepth = 32

// typeEnd is the index after the type written at k, -1 when no type is written there.
func (s *structure) typeEnd(k, depth int) int {
	if depth > maxTypeDepth {
		return -1
	}
	if s.is(k, "|") || s.is(k, "&") { // a union written with a leading sign
		k++
	}
	for k < len(s.t) {
		for s.word(k, "keyof") || s.word(k, "typeof") || s.word(k, "readonly") || s.word(k, "unique") || s.word(k, "asserts") {
			if _, ok := s.ident(k + 1); !ok && !s.is(k+1, "{") && !s.is(k+1, "(") && !s.is(k+1, "[") {
				break
			}
			k++
		}
		switch {
		case s.is(k, "{") || s.is(k, "[") || s.is(k, "("):
			if s.match[k] < 0 {
				return -1
			}
			k = s.match[k] + 1
		case s.t[k].Kind == Str || s.t[k].Kind == Num:
			k++
		case s.t[k].Kind == Ident:
			for k++; s.is(k, "."); k += 2 {
				if _, ok := s.ident(k + 1); !ok {
					return -1
				}
			}
			if s.word(k, "is") { // a type predicate: `x is T`
				k++
				continue
			}
			if s.is(k, "<") {
				for more := true; more; {
					if k = s.typeEnd(k+1, depth+1); k < 0 {
						return -1
					}
					more = s.is(k, ",")
				}
				if !s.is(k, ">") {
					return -1
				}
				k++
			}
		default:
			return -1
		}
		for s.is(k, "[") { // T[], T["key"]
			if s.match[k] < 0 {
				return -1
			}
			k = s.match[k] + 1
		}
		if !s.is(k, "|") && !s.is(k, "&") {
			return k
		}
		k++
	}
	return -1
}

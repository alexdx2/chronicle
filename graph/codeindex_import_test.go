package graph

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func indexOf(files ...string) *CodeIndex {
	x := &CodeIndex{Files: files}
	x.Finish(NewIndexTypes())
	return x
}

func resolveWant(t *testing.T, x *CodeIndex, from, spec string, want ...string) {
	t.Helper()
	got := x.ResolveImport(from, spec)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("ResolveImport(%s, %q) = %v, want %v", from, spec, got, want)
	}
}

// The lookup tables are built once: a repository of twenty thousand files resolves thousands of
// imports in well under a second. (The first version scanned every file for every import.)
func TestResolveImport_LargeRepositoryUsesTheIndex(t *testing.T) {
	var files []string
	for d := 0; d < 200; d++ {
		for f := 0; f < 100; f++ {
			files = append(files, fmt.Sprintf("pkg%d/sub/mod%d.py", d, f))
		}
	}
	x := indexOf(files...)
	start := time.Now()
	for i := 0; i < 5000; i++ {
		from := fmt.Sprintf("pkg%d/sub/mod%d.py", i%200, i%100)
		if got := x.ResolveImport(from, fmt.Sprintf("pkg%d.sub.mod%d", (i*7)%200, (i*3)%100)); len(got) != 1 {
			t.Fatalf("import %d: %v", i, got)
		}
		if got := x.ResolveImport(from, fmt.Sprintf(".mod%d", (i*3)%100)); len(got) != 1 {
			t.Fatalf("relative import %d: %v", i, got)
		}
		x.ResolveImport(from, fmt.Sprintf("third.party%d.thing", i)) // no repository file
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("15000 resolutions over 20000 files took %v", d)
	}
}

// What an import may name is the lexicon's imports section: a bare package of an ecosystem stays
// outside the repository, an alias or a path from the repository's directories does not.
func TestResolveImport_RulesOfTheLanguageGroup(t *testing.T) {
	x := indexOf(
		"src/lib/axios.ts", "src/app/main.ts", "src/app/util.ts", "src/lib/index.ts",
		"server/http.go", "server/main.go", "svc/RestController.kt", "svc/Api.java",
		"app/models/user.py", "app/views.py", "scripts/helper.rb",
	)
	// a package of the ecosystem is no repository file, even when a file has its name
	resolveWant(t, x, "src/app/main.ts", "axios")
	resolveWant(t, x, "server/main.go", "net/http")
	resolveWant(t, x, "svc/Api.java", "org.springframework.web.bind.annotation.RestController")
	// relative and aliased paths resolve
	resolveWant(t, x, "src/app/main.ts", "./util", "src/app/util.ts")
	resolveWant(t, x, "src/app/main.ts", "../lib", "src/lib/index.ts")
	resolveWant(t, x, "src/app/main.ts", "@/lib/axios", "src/lib/axios.ts")
	// a path from a directory of the repository (a base URL), a dotted module, a Go package directory
	resolveWant(t, x, "src/app/main.ts", "src/lib/axios", "src/lib/axios.ts")
	resolveWant(t, x, "app/views.py", "app.models.user", "app/models/user.py")
	resolveWant(t, x, "app/views.py", ".models.user", "app/models/user.py")
	resolveWant(t, x, "svc/Api.java", "svc.RestController", "svc/RestController.kt")
	// a file of another language group is never the answer
	resolveWant(t, x, "src/app/main.ts", "../../server/http")
	resolveWant(t, x, "app/views.py", "server.http")
}

// A relative specifier depends on the directory of the importer, so the memo keys on it.
func TestResolveImport_MemoKeysOnTheImportersDirectory(t *testing.T) {
	x := indexOf("a/x.ts", "a/y.ts", "b/x.ts", "b/z.ts")
	resolveWant(t, x, "a/y.ts", "./x", "a/x.ts")
	resolveWant(t, x, "b/z.ts", "./x", "b/x.ts")
	resolveWant(t, x, "a/y.ts", "./x", "a/x.ts")
}

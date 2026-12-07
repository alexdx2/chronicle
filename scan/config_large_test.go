package scan

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// largeRepo writes a repository of n source files in four languages: every file holds routes,
// imports two siblings and calls a request wrapper, the shape that made the config pass
// quadratic (every import of every route site scanned every file of the repository).
func largeRepo(t testing.TB, n int) (root string, files []string) {
	root = t.TempDir()
	write := func(p, body string) {
		fp := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	write("src/http.ts", "export function apiFetch(base: string, path: string) { return fetch(`${base}${path}`) }\n")
	for i := 0; i < n; i++ {
		dir := fmt.Sprintf("m%d/sub", i/25)
		var b strings.Builder
		switch i % 4 {
		case 0:
			fmt.Fprintf(&b, "import { Router } from 'express'\nimport { h%d } from './f%d'\nimport { h%d } from '../../m%d/sub/f%d'\nconst r = Router()\n", i, i+1, i+4, (i+4)/25, i+4)
			for k := 0; k < 12; k++ {
				fmt.Fprintf(&b, "r.get('/svc%d/items%d/:id', h%d)\n", i, k, i)
			}
			fmt.Fprintf(&b, "export const h%d = (req, res) => res.end()\nexport default r\n", i)
			write(fmt.Sprintf("%s/f%d.ts", dir, i), b.String())
		case 1:
			fmt.Fprintf(&b, "from flask import Blueprint\nfrom .f%d import view\nfrom m%d.sub.f%d import view as other\nbp = Blueprint('b%d', __name__, url_prefix='/py%d')\n", i+1, (i+4)/25, i+4, i, i)
			for k := 0; k < 12; k++ {
				fmt.Fprintf(&b, "@bp.get('/items%d')\ndef item%d():\n    return 'ok'\n", k, k)
			}
			write(fmt.Sprintf("%s/f%d.py", dir, i), b.String())
		case 2:
			fmt.Fprintf(&b, "package m\n\nimport (\n\t\"net/http\"\n\t\"example.com/app/m%d/sub\"\n)\n\nfunc Routes%d(mux *http.ServeMux) {\n", (i+4)/25, i)
			for k := 0; k < 12; k++ {
				fmt.Fprintf(&b, "\tmux.HandleFunc(\"GET /go%d/items%d\", sub.H)\n", i, k)
			}
			b.WriteString("}\n")
			write(fmt.Sprintf("%s/f%d.go", dir, i), b.String())
		default:
			fmt.Fprintf(&b, "package com.acme.m%d;\n\nimport org.springframework.web.bind.annotation.*;\nimport com.acme.m%d.F%d;\n\n@RestController\n@RequestMapping(\"/java%d\")\npublic class F%d {\n", i, (i+4)/25, i+4, i, i)
			for k := 0; k < 12; k++ {
				fmt.Fprintf(&b, "  @GetMapping(\"/items%d\")\n  public String item%d() { return \"ok\"; }\n", k, k)
			}
			b.WriteString("}\n")
			write(fmt.Sprintf("%s/F%d.java", dir, i), b.String())
		}
	}
	write("go.mod", "module example.com/app\n\ngo 1.22\n")
	return root, files
}

// TestConfigPass_LargeRepositoryStaysLinear is the guard of the config pass: it was quadratic in
// the number of files (five thousand files did not finish in ten minutes). The budget is far
// above what the linear pass needs and far below what the quadratic one took at a fifth of the size.
func TestConfigPass_LargeRepositoryStaysLinear(t *testing.T) {
	if testing.Short() {
		t.Skip("large repository")
	}
	n := 5000
	root, files := largeRepo(t, n)
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	cfg, _ := ReadConfigHosts(root, files)
	took := time.Since(start)
	t.Logf("config pass over %d files: %v", n, took)
	if cfg.RouteModel == nil || len(cfg.RouteModel.Sites) < n*3 {
		t.Fatalf("route model has %v sites for %d files", cfg.RouteModel != nil, n)
	}
	if took > 30*time.Second {
		t.Errorf("the config pass over %d files took %v, budget 30s", n, took)
	}
}

// The time grows with the size, not with its square: from 1000 to 2500 to 5000 files each step must
// stay near the ratio of the sizes (the quadratic pass took 38 s at 1000 files and 183 s at 2500).
func TestConfigPass_TimeGrowsLinearly(t *testing.T) {
	if testing.Short() {
		t.Skip("large repository")
	}
	took := map[int]time.Duration{}
	for _, n := range []int{1000, 2500, 5000} {
		root, files := largeRepo(t, n)
		start := time.Now()
		ReadConfigHosts(root, files)
		took[n] = time.Since(start)
	}
	t.Logf("1000 files %v, 2500 files %v, 5000 files %v", took[1000], took[2500], took[5000])
	if took[5000] > 4*took[2500]+time.Second || took[2500] > 4*took[1000]+time.Second {
		t.Errorf("not linear: %v", took)
	}
}

package e2e

import (
	"context"
	"strings"
	"testing"

	"github.com/alexdx2/chronicle-core/llm"
	"github.com/alexdx2/chronicle-core/scan"
)

// The type of a file's node, in order: what the model's reading of the file's
// current content STATES; what the structural reading of that content derives;
// the type the node has; what a class name suggests.

const (
	invFile     = "src/inventory.service.ts"
	invQName    = ":src/inventory-service"
	invProvider = "import { Injectable } from '@nestjs/common';\n\n@Injectable()\nexport class InventoryService {\n  list() { return []; }\n}\n"
	invCtrl     = "import { Controller, Get } from '@nestjs/common';\n\n@Controller('inventory')\nexport class InventoryService {\n  @Get('items')\n  list() { return []; }\n}\n"
	invPlain    = "export class InventoryService {\n  list() { return []; }\n}\n"
	shelfFile   = "src/shelf.service.ts"
	shelfSource = "import { Injectable } from '@nestjs/common';\nimport { InventoryService } from './inventory.service';\n\n@Injectable()\nexport class ShelfService {\n  constructor(private readonly inventory: InventoryService) {}\n}\n"
)

// structuralScan is `chronicle scan --full --no-extract`: no model reads a file.
func (s *updateStand) structuralScan() {
	s.t.Helper()
	s.reopen()
	if _, err := scan.FullScan(context.Background(), s.g, scan.FullOptions{
		RepoRoot: s.root, ProjectPath: tjDomain, Backend: llm.NewFake(s.fake), Concurrency: 1, NoExtract: true,
	}); err != nil {
		s.t.Fatalf("structural-only scan: %v", err)
	}
	s.graphUpdate()
}

func wantOneNode(t *testing.T, s *updateStand, when, qname, typ string) {
	t.Helper()
	got := activeCodeNodesOf(t, s, qname)
	want := "code:" + typ + ":" + tjDomain + qname
	if len(got) != 1 || got[0].NodeKey != want || got[0].NodeType != typ {
		t.Errorf("%s: nodes of %s = %v, want only %s", when, qname, nodeKeys(got), want)
	}
}

// No model at all. The structural pass is a reading of the file's content, not
// a default: a file that gains @Controller where it had @Injectable moves.
func TestFileNodeType_StructuralOnlyRetypesOnDecoratorChange(t *testing.T) {
	s := newRepoStand(t, map[string]string{
		"package.json": shopPackage, invFile: invProvider, shelfFile: shelfSource,
	}, nil)
	s.structuralScan()
	wantOneNode(t, s, "first structural scan", invQName, "provider")
	verifyJournal(t, s.g)
	base := rekeyEvents(t, s)

	s.edit(invFile, func(string) string { return invCtrl })
	s.commit("the service becomes a controller")
	s.structuralScan()
	wantOneNode(t, s, "after the decorator changed", invQName, "controller")
	if n := rekeyEvents(t, s) - base; n != 1 {
		t.Errorf("the decorator change wrote %d node_rekey events, want exactly 1", n)
	}
	verifyJournal(t, s.g)

	// And nothing moves it again while the file stays as it is.
	s.edit(shelfFile, appendComment)
	s.commit("touch the importer")
	s.structuralScan()
	wantOneNode(t, s, "after the importer's structural rescan", invQName, "controller")
	if n := rekeyEvents(t, s) - base; n != 1 {
		t.Errorf("%d node_rekey events in all, want 1", n)
	}
	verifyJournal(t, s.g)
}

// A reading that has facts and names no type (no from_type on the file, none
// on a fact) states nothing about what the file is: the structural reading's
// controller stands. Through the commands this held before the rule (a guard):
// the commit of a TypeScript answer copies the decorator's type onto the row.
// graph.TestFileNodeType_ReadingWithoutTypeDoesNotOverrideAST is the case
// where the row reaches the resolver without one.
func TestFileNodeType_ReadingWithoutTypeKeepsTheDecoratorType(t *testing.T) {
	for _, path := range []string{"U", "F"} {
		t.Run(path, func(t *testing.T) {
			s := newRepoStand(t, map[string]string{
				"package.json": shopPackage, invFile: invCtrl, shelfFile: shelfSource,
			}, map[string]map[string]any{
				invFile: {"status": "extracted", "facts": []any{
					map[string]any{"kind": "http_call", "method": "GET", "target": "https://stock.example.com/items"},
				}},
			})
			s.fullScan()
			wantOneNode(t, s, "first scan", invQName, "controller")
			if n := rekeyEvents(t, s); n != 0 {
				t.Errorf("first scan: %d node_rekey events, want 0", n)
			}
			verifyJournal(t, s.g)

			s.edit(invFile, appendComment)
			s.commit("touch the file")
			if path == "U" {
				s.refreshExtract()
			} else {
				s.fullScan()
			}
			wantOneNode(t, s, "after the file was read again", invQName, "controller")
			if n := rekeyEvents(t, s); n != 0 {
				t.Errorf("%d node_rekey events in all, want 0", n)
			}
			verifyJournal(t, s.g)
		})
	}
}

// A plain class: the structural pass derives no type for it, the model states
// controller. The model's reading holds through structural-only scans, with
// the file unchanged and with it changed (the structural reading of the new
// content still derives nothing, so the node keeps the type it has). When the
// change adds a decorator, the structural reading derives a type and it
// applies. (The precedence between a model's stated type and a different
// structural one is graph.TestFileNodeType_ModelStatedTypeBeatsAST: through
// the commands the commit of a TypeScript answer puts the decorator's type on
// the model's row — MergeASTFacts — so the two never differ there.)
func TestFileNodeType_ModelStatedTypeHoldsThroughStructuralScans(t *testing.T) {
	s := newRepoStand(t, map[string]string{
		"package.json": shopPackage, invFile: invPlain, shelfFile: shelfSource,
	}, map[string]map[string]any{
		invFile: {"status": "extracted", "from_type": "controller", "facts": []any{
			map[string]any{"kind": "endpoint", "method": "GET", "target": "/inventory/items"},
		}},
	})
	s.fullScan()
	wantOneNode(t, s, "first scan", invQName, "controller")
	verifyJournal(t, s.g)
	base := rekeyEvents(t, s)
	step := func(when, typ string, rekeys int) {
		t.Helper()
		wantOneNode(t, s, when, invQName, typ)
		if n := rekeyEvents(t, s) - base; n != rekeys {
			t.Errorf("%s: %d node_rekey events since the first scan, want %d", when, n, rekeys)
		}
		verifyJournal(t, s.g)
	}

	s.edit(shelfFile, appendComment)
	s.commit("touch the importer")
	s.structuralScan()
	step("structural-only rescan, file unchanged", "controller", 0)

	s.edit(invFile, func(src string) string { return strings.Replace(src, "return [];", "return [1];", 1) })
	s.commit("change the file, still a plain class")
	s.structuralScan()
	step("structural-only rescan, file changed, nothing derived", "controller", 0)

	s.fullScan()
	step("the model read the new blob", "controller", 0)

	s.edit(invFile, func(src string) string { return "@Injectable()\n" + src })
	s.commit("the class gains @Injectable")
	s.structuralScan()
	step("structural-only rescan, the decorator derives provider", "provider", 1)
}

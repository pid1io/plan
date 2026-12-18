package engine

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pid1io/plan/internal/ui"
)

// Every deploy step must say whether it can cost money: the plan shows the
// note next to everything it creates.
func TestEveryStepHasACost(t *testing.T) {
	fset := token.NewFileSet()
	found := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if isStep(lit.Type) {
				found++
				check(t, fset, lit)
			}
			// []engine.Step{{Name: ...}, ...}: the elements leave out the type.
			if arr, ok := lit.Type.(*ast.ArrayType); ok && isStep(arr.Elt) {
				for _, e := range lit.Elts {
					if el, ok := e.(*ast.CompositeLit); ok && el.Type == nil {
						found++
						check(t, fset, el)
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if found < 30 {
		t.Fatalf("found only %d engine.Step literals: is the walk looking in the right place?", found)
	}
}

func isStep(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "Step" {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == "engine"
}

func check(t *testing.T, fset *token.FileSet, lit *ast.CompositeLit) {
	t.Helper()
	for _, e := range lit.Elts {
		if kv, ok := e.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Cost" {
				return
			}
		}
	}
	t.Errorf("%s: engine.Step without a Cost (ui.Free or ui.Costs(...))", fset.Position(lit.Pos()))
}

func TestPaidSteps(t *testing.T) {
	res := []Result{
		{Step{Name: "vm", Cost: ui.Costs("by the hour")}, Missing, ""},
		{Step{Name: "rule", Cost: ui.Free}, Missing, ""},
		{Step{Name: "ip", Cost: ui.Costs("monthly")}, Exists, ""}, // already paid for: not new
		{Step{Name: "build", Cost: ui.Costs("per minute")}, Always, ""},
		{Step{Name: "upload", Cost: ui.Free}, Always, ""},
		{Step{Name: "mystery"}, Missing, ""}, // unknown counts as paid
	}
	var got []string
	for _, r := range PaidSteps(res) {
		got = append(got, r.Step.Name)
	}
	if strings.Join(got, ",") != "vm,build,mystery" {
		t.Fatalf("paid steps = %v", got)
	}
}

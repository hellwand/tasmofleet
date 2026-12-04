package model

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"testing"
)

// Why (#895): the build profile form offers exactly the families the firmware guard knows. A family added to the
// constants but not to ChipFamilies could never be chosen for a profile, and a family in the list that is no
// constant would offer a chip the guard refuses. The test reads the constants from device.go, so the list cannot
// drift from them without this test failing.
func TestChipFamiliesListEveryKnownFamily(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "device.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var consts []ChipFamily
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, sp := range gd.Specs {
			vs := sp.(*ast.ValueSpec)
			typ, ok := vs.Type.(*ast.Ident)
			if !ok || typ.Name != "ChipFamily" {
				continue
			}
			for _, v := range vs.Values {
				if lit, ok := v.(*ast.BasicLit); ok && len(lit.Value) > 2 {
					consts = append(consts, ChipFamily(lit.Value[1:len(lit.Value)-1]))
				}
			}
		}
	}
	if len(consts) < 8 {
		t.Fatalf("found only %d chip family constants: the test no longer reads device.go", len(consts))
	}
	for _, c := range consts {
		if !slices.Contains(ChipFamilies, c) {
			t.Errorf("ChipFamilies lacks the known family %q", c)
		}
	}
	for _, c := range ChipFamilies {
		if !slices.Contains(consts, c) {
			t.Errorf("ChipFamilies lists %q, which is no known family", c)
		}
	}
	if len(consts) != len(ChipFamilies) {
		t.Errorf("%d constants, %d listed", len(consts), len(ChipFamilies))
	}
}

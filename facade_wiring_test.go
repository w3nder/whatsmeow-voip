package voip

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func runtimeCalls(t *testing.T, name, source string) map[string]bool {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", name, err)
	}
	calls := make(map[string]bool)
	for _, decl := range file.Decls {
		if gen, ok := decl.(*ast.GenDecl); ok && gen.Tok == token.IMPORT {
			continue
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				calls[fn.Name] = true
			case *ast.SelectorExpr:
				calls[fn.Sel.Name] = true
			}
			return true
		})
	}
	return calls
}

func TestRuntimeLinesResumeAfterABraceLessTestItem(t *testing.T) {
	calls := runtimeCalls(t, "scan.go", "package p\nfunc before() {}\nconst onlyInTests uint8 = 1\nfunc after() { signaling.BuildMuteV2() }\n")
	if !calls["BuildMuteV2"] {
		t.Fatalf("runtime code after a brace-less item must still be scanned: %v", calls)
	}
	if calls["onlyInTests"] {
		t.Fatalf("the declaration itself is not a runtime call: %v", calls)
	}
}

func TestCallStanzaBuildersAreWiredToTheRuntime(t *testing.T) {
	unwired := []string{"Heartbeat", "RelayLatencyReport"}
	source, err := os.ReadFile(filepath.Join("signaling", "call.go"))
	if err != nil {
		t.Fatal(err)
	}
	builders, err := parser.ParseFile(token.NewFileSet(), "call.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	callers, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	callers = append(callers, filepath.Join("signaling", "signaling_plan.go"), filepath.Join("signaling", "group_call.go"))
	wired := make(map[string]bool)
	for _, path := range callers {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for name := range runtimeCalls(t, path, string(data)) {
			wired[name] = true
		}
	}
	for _, decl := range builders.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Build") {
			continue
		}
		suffix := strings.TrimPrefix(fn.Name.Name, "Build")
		if !wired[fn.Name.Name] && !slices.Contains(unwired, suffix) {
			t.Errorf("%s has no runtime caller: send it, or list it as unwired with why", fn.Name.Name)
		}
	}
	for _, suffix := range unwired {
		if wired["Build"+suffix] {
			t.Errorf("Build%s is wired now; drop it from the unwired list", suffix)
		}
	}
}

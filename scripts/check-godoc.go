// check-godoc reports exported top-level identifiers and packages that have
// no godoc comment. It is a lightweight, dependency-free AST scan for the
// Stable/Beta public layers.
//
// Usage:
//
//	go run scripts/check-godoc.go [-strict] [pkg...]
//
// Exemptions live below in exemptIdentifiers. The tool is not wired into CI;
// `make godoc` runs it so documentation drift stays visible.
package main

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// defaultPackages are the Beta API layers whose exported identifiers must
// carry godoc.
var defaultPackages = []string{
	"session",
	"session/factory",
	"session/client",
}

// packageDocPackages are the Stable/Beta packages that must carry a package
// comment. Identifier checks stay limited to defaultPackages.
var packageDocPackages = []string{
	"agent/types", "agent/engine", "agent/model", "agent/tools", "agent/pipeline",
	"agent/approval", "agentapi", "pkg/sandbox", "pkg/tokencount", "pkg/errors",
	"pkg/logger", "session", "session/factory", "session/client", "session/config",
	"session/chatstore", "agent/skills", "agent/memory", "agent/memory/providers",
	"agent/home", "agent/transcript", "agent/execution", "agent/context",
	"agent/conversation", "agent/mcp",
}

// exemptIdentifiers lists exported identifiers that intentionally carry no
// godoc. Keys are "<dir>.<name>". Keep this list short and justify each entry.
var exemptIdentifiers = map[string]string{}

// missingDoc is one undocumented exported identifier.
type missingDoc struct {
	Pos  token.Position
	Name string
	Kind string
}

// scanPackage reports exported top-level identifiers in dir that lack a doc
// comment. It excludes test files and generated files.
func scanPackage(dir string, checkIdentifiers bool) ([]missingDoc, error) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	var missing []missingDoc
	var pkgName string
	var pkgPos token.Position
	packageDoc := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		if ast.IsGenerated(file) {
			continue
		}
		if pkgName == "" {
			pkgName = file.Name.Name
			pkgPos = fset.Position(file.Package)
		}
		if hasDoc(file.Doc) {
			packageDoc = true
		}
		if checkIdentifiers {
			for _, ident := range undocumentedTopLevel(file) {
				kind := "ident"
				if ident.Obj != nil {
					kind = ident.Obj.Kind.String()
				}
				missing = append(missing, missingDoc{
					Pos:  fset.Position(ident.Pos()),
					Name: ident.Name,
					Kind: kind,
				})
			}
		}
	}
	if pkgName != "" && !packageDoc {
		missing = append(missing, missingDoc{Pos: pkgPos, Name: pkgName, Kind: "package"})
	}
	return missing, nil
}

// undocumentedTopLevel returns exported top-level identifiers in file whose
// declarations have no doc comment. A doc on a var/const/type block counts
// for every name in the block unless a spec overrides it.
func undocumentedTopLevel(file *ast.File) []*ast.Ident {
	var missing []*ast.Ident
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv != nil || !d.Name.IsExported() || hasDoc(d.Doc) {
				continue
			}
			missing = append(missing, d.Name)
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				doc := d.Doc
				var names []*ast.Ident
				switch s := spec.(type) {
				case *ast.TypeSpec:
					names = append(names, s.Name)
					if s.Doc != nil {
						doc = s.Doc
					}
				case *ast.ValueSpec:
					names = append(names, s.Names...)
					if s.Doc != nil {
						doc = s.Doc
					}
				default:
					continue
				}
				if hasDoc(doc) {
					continue
				}
				for _, n := range names {
					if n.IsExported() {
						missing = append(missing, n)
					}
				}
			}
		}
	}
	return missing
}

func hasDoc(doc *ast.CommentGroup) bool {
	return doc != nil && len(doc.List) > 0 && strings.TrimSpace(doc.Text()) != ""
}

// filterExempt drops entries listed in exemptIdentifiers for pkg.
func filterExempt(pkg string, missing []missingDoc) (kept []missingDoc, exempted int) {
	for _, m := range missing {
		if _, ok := exemptIdentifiers[pkg+"."+m.Name]; ok {
			exempted++
			continue
		}
		kept = append(kept, m)
	}
	return kept, exempted
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the checker and returns the process exit code. It is separated
// from main so the flag handling and reporting paths can be exercised in tests.
func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-godoc", flag.ContinueOnError)
	fs.SetOutput(stderr)
	strict := fs.Bool("strict", false, "exit non-zero when undocumented identifiers remain")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	checks, pkgs := selectPackages(fs.Args())

	total := 0
	for _, pkg := range pkgs {
		reported, _, ok := reportPackage(pkg, checks[pkg], stdout, stderr)
		if !ok {
			return 2
		}
		total += reported
	}

	_, _ = fmt.Fprintf(stdout, "total undocumented top-level identifiers: %d\n", total)
	if *strict && total > 0 {
		return 1
	}
	return 0
}

// selectPackages returns the check flags and ordered package list. Explicit
// arguments check both identifiers and package docs; the default set checks
// identifiers for defaultPackages and only package docs for the rest.
func selectPackages(args []string) (map[string]bool, []string) {
	checks := make(map[string]bool)
	if len(args) > 0 {
		for _, p := range args {
			checks[p] = true
		}
		return checks, args
	}
	for _, p := range defaultPackages {
		checks[p] = true
	}
	for _, p := range packageDocPackages {
		if _, ok := checks[p]; !ok {
			checks[p] = false
		}
	}
	pkgs := make([]string, 0, len(checks))
	for p := range checks {
		pkgs = append(pkgs, p)
	}
	sort.Strings(pkgs)
	return checks, pkgs
}

// reportPackage scans one package and prints its findings. It returns the
// reported and exempted counts, and false only on a scan error.
func reportPackage(pkg string, checkDocs bool, stdout, stderr io.Writer) (int, int, bool) {
	missing, err := scanPackage(pkg, checkDocs)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "check-godoc: %v\n", err)
		return 0, 0, false
	}
	reported, skipped := filterExempt(pkg, missing)
	sort.Slice(reported, func(i, j int) bool {
		return reported[i].Pos.String() < reported[j].Pos.String()
	})
	for _, m := range reported {
		_, _ = fmt.Fprintf(stdout, "%s: %s %s: missing doc comment\n", m.Pos, m.Kind, m.Name)
	}
	_, _ = fmt.Fprintf(stdout, "%s: %d undocumented (exempt %d)\n", pkg, len(reported), skipped)
	return len(reported), skipped, true
}

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestViewBuildRefusesToReportSuccessOverBrokenGo is the command-level half of
// the same guarantee.
//
// A view with no `@extends` whose struct sits outside the `@go` block produced
// `_ = data` followed by `d.Name`. That parses, so the compiler wrote the file,
// printed "1 view(s) compiled" and exited zero -- and the person found out at
// `go build`, as `undefined: d`, in a file whose header says DO NOT EDIT.
func TestViewBuildRefusesToReportSuccessOverBrokenGo(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, viewsDir, "home"+viewSuffix)
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	// The `type` line is markup here, not Go: only an @go block declares.
	if err := os.WriteFile(source, []byte(
		"//go:build kyse\n\npackage views\n\ntype HomeData struct{ Name string }\n\n<h1>Hello {{ .Name }}</h1>\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	out := &strings.Builder{}
	err := compileViews(root, out)
	if err == nil {
		t.Fatal("view:build reported success over Go that does not compile")
	}
	if strings.Contains(out.String(), "compiled") {
		t.Errorf("it also printed a success line:\n%s", out.String())
	}
	if !strings.Contains(err.Error(), "home"+viewSuffix) {
		t.Errorf("the error does not name the view: %v", err)
	}
	if !strings.Contains(err.Error(), "@go") {
		t.Errorf("the error does not say what to do: %v", err)
	}
}

// TestPagesWithDifferentDataShareOneLayout is the regression this file exists
// for.
//
// `aru make:auth` replaces layouts/app with one of its own. When that layout was
// typed by the kit's own struct, every page the project already had -- the ones
// `aru make:module` writes, each with its own data -- started answering 500:
//
//	view "layouts.app" takes AuthPage and got views.InvoicesIndexData.
//	The controller and the view disagree about the data
//
// A layout renders with an interface, so it renders whatever satisfies it. The
// struct it also declares is only what a page inheriting from it takes.
func TestPagesWithDifferentDataShareOneLayout(t *testing.T) {
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, viewsDir, name+viewSuffix)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	write("layouts/app", "//go:build kyse\n\npackage views\n\n@go\n"+
		"type Layout interface{ PageTitle() string }\n\n"+
		"type AuthPage struct{ Page }\n"+
		"@endgo\n\n"+
		"<title>{{ .PageTitle() }}</title>\n@yield('content')\n")

	// A page with its own data, which is what make:module writes.
	write("invoices/index", "//go:build kyse\n\npackage views\n\n@go\n"+
		"type InvoicesIndexData struct {\n\tPage\n\tInvoices []string\n}\n"+
		"@endgo\n\n@extends('layouts.app')\n\n@section('content')\n{{ .Invoices }}\n@endsection\n")

	// And a page with none, which is what make:auth writes: it renders with the
	// struct the layout declares.
	write("welcome", "//go:build kyse\n\npackage views\n\n"+
		"@extends('layouts.app')\n\n@section('content')\n<p>hello</p>\n@endsection\n")

	if err := compileViews(root, &strings.Builder{}); err != nil {
		t.Fatalf("compileViews: %v", err)
	}

	read := func(name string) string {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(root, viewsDir, name+".go"))
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	if got := read("layouts_app"); !strings.Contains(got, "data.(Layout)") {
		t.Errorf("the layout does not render with its interface, so only one page can reach it:\n%s", got)
	}
	if got := read("invoices_index"); !strings.Contains(got, "data.(InvoicesIndexData)") {
		t.Errorf("the page does not render with its own struct:\n%s", got)
	}
	if got := read("welcome"); !strings.Contains(got, "data.(AuthPage)") {
		t.Errorf("a page that declares nothing did not inherit the layout's struct:\n%s", got)
	}
}

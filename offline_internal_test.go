package main

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// The switch is one thing and it is proved three times, because the three
// touchpoints are reached from different commands and each dials in its own way:
// the go command places the component library, an HTTP client downloads the
// stylesheet compiler, and another downloads a font.

// dialCounter is a proxy that counts what the go command asks it for.
//
// It is the only honest way to say "nothing was dialled" about a program that
// shells out: the go command opens its own sockets, so the test cannot watch
// them from inside this process. GOPROXY makes every module fetch go through
// this server instead, and a request that never arrives is a fetch that never
// happened.
func dialCounter(t *testing.T) (url string, dials *atomic.Int64) {
	t.Helper()

	var count atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		count.Add(1)
		http.Error(w, "not here", http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	return server.URL, &count
}

// refusedDials counts every connection this process opens, and opens none.
//
// The two HTTP touchpoints build their client with no transport of their own, so
// they go through http.DefaultTransport -- replacing its dialler is the whole
// process saying what it tried to connect to. A count of zero is then a
// measurement rather than an inference, and the test needs no network to run
// even when the gate it covers is broken.
func refusedDials(t *testing.T) *atomic.Int64 {
	t.Helper()

	var dials atomic.Int64
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.DialContext = func(_ context.Context, network, address string) (net.Conn, error) {
		dials.Add(1)
		return nil, fmt.Errorf("this test refuses every dial, and something dialled %s %s", network, address)
	}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous })
	return &dials
}

// goWithNothingCached points the go command at an empty cache and at the
// counting proxy, so any module it wants has to be fetched and every fetch is
// visible.
func goWithNothingCached(t *testing.T) *atomic.Int64 {
	t.Helper()

	outsideTheWorkspace(t)
	proxy, dials := dialCounter(t)
	t.Setenv("GOMODCACHE", t.TempDir())
	t.Setenv("GOPROXY", proxy)
	t.Setenv("GOSUMDB", "off")
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOTOOLCHAIN", "local")
	return dials
}

// projectRequiringTheComponentLibrary writes a module that requires kyse and has
// no copy of it anywhere.
func projectRequiringTheComponentLibrary(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"),
		"module example.test/offline\n\ngo 1.25.0\n\nrequire "+componentLibrary+" v0.2.0\n")
	return root
}

// TestOfflineRefusesToDownloadTheComponentLibrary is the go command touchpoint.
//
// A fresh clone has the library in go.mod and nowhere on disk, so the stylesheet
// build downloads it. Offline, that download is the whole failure: it has to be
// refused before the go command dials, and the refusal has to say where a copy
// belongs -- otherwise the person is left with a transport error naming a proxy
// they did not configure.
func TestOfflineRefusesToDownloadTheComponentLibrary(t *testing.T) {
	goTool(t)
	dials := goWithNothingCached(t)
	t.Setenv(offlineEnv, "1")

	root := projectRequiringTheComponentLibrary(t)

	input, err := stylesheetInput(root)
	if err == nil {
		t.Fatalf("offline, the stylesheet was compiled by fetching the component library:\n%s", input)
	}
	if !strings.Contains(err.Error(), componentLibrary) {
		t.Errorf("the refusal does not name what would have been fetched: %v", err)
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("offline, the go command reached the network %d times", n)
	}
}

// TestOnlineStillDownloadsTheComponentLibrary is the control for the test above.
//
// Without it, a counter that stays at zero proves nothing: a proxy nobody ever
// consults counts zero whether the switch works or the harness is broken. With
// the switch off the same project must dial, and the same counter must see it.
func TestOnlineStillDownloadsTheComponentLibrary(t *testing.T) {
	goTool(t)
	dials := goWithNothingCached(t)
	t.Setenv(offlineEnv, "")

	root := projectRequiringTheComponentLibrary(t)

	// The proxy answers 404 to everything, so this fails -- and failing after
	// dialling is exactly the behaviour the switch exists to prevent.
	if _, err := stylesheetInput(root); err == nil {
		t.Fatal("a component library that is published nowhere was resolved")
	}
	if dials.Load() == 0 {
		t.Fatal("the go command never consulted the proxy, so this test cannot tell a refusal from a broken harness")
	}
}

// TestOfflineRefusesToDownloadTheStylesheetCompiler is the release-asset
// touchpoint.
//
// The Tailwind binary is cached under the home directory, so an empty home is a
// machine that has never built views. Offline, the build has to say which binary
// is missing and where to put it, before it asks GitHub for it.
func TestOfflineRefusesToDownloadTheStylesheetCompiler(t *testing.T) {
	dials := refusedDials(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv(offlineEnv, "1")

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.test/views\n\ngo 1.25.0\n")
	writeFile(t, filepath.Join(root, "arandu.toml"), "[tools]\ntailwindcss = \"v0.0.0-none\"\n")
	writeFile(t, filepath.Join(root, stylesheetSource), "@import \"tailwindcss\";\n")

	var stdout, stderr bytes.Buffer
	err := buildViews(root, &stdout, &stderr)
	if err == nil {
		t.Fatal("offline, the stylesheet compiler was downloaded and the build went on")
	}
	if !strings.Contains(err.Error(), "tailwindcss") {
		t.Errorf("the refusal does not name the binary that is missing: %v", err)
	}
	if !strings.Contains(err.Error(), filepath.Join(home, ".arandu", "bin")) {
		t.Errorf("the refusal does not say where the binary belongs: %v", err)
	}
	// The download announces itself on stdout immediately before it starts, so
	// this line is the record of a dial that the refusal was supposed to prevent.
	if strings.Contains(stdout.String(), "downloading") {
		t.Errorf("offline, the download started anyway:\n%s", stdout.String())
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("offline, the stylesheet compiler was fetched over %d connections", n)
	}
}

// TestOfflineRefusesToDownloadAFont is the font touchpoint.
//
// A catalogue install is a download and nothing else: there is no cache to fall
// back on, so offline it is always a refusal. It has to name the family and the
// directory a file of one's own would go in, because `--file` is the way out and
// the person has to be told there is one.
func TestOfflineRefusesToDownloadAFont(t *testing.T) {
	dials := refusedDials(t)
	chdir(t, bareProject(t))
	t.Setenv(offlineEnv, "1")

	var stdout, stderr bytes.Buffer
	err := fontAdd([]string{"Young Serif", "--as", "display"}, &stdout, &stderr)
	if err == nil {
		t.Fatal("offline, the font was downloaded")
	}
	if !strings.Contains(err.Error(), "Young Serif") {
		t.Errorf("the refusal does not name the family: %v", err)
	}
	if !strings.Contains(err.Error(), fontDir) {
		t.Errorf("the refusal does not say where a font of one's own belongs: %v", err)
	}
	// Printed immediately before the fetch, so its absence is the proof that
	// nothing was fetched.
	if strings.Contains(stdout.String(), "fetching") {
		t.Errorf("offline, the fetch started anyway:\n%s", stdout.String())
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("offline, the font was fetched over %d connections", n)
	}
}

// TestTheFlagSaysTheSameThingAsTheEnvironment keeps the two halves of one switch
// from drifting.
//
// A switch spelled two ways is two switches the moment they disagree, and the
// one somebody types is the one that would be wrong.
func TestTheFlagSaysTheSameThingAsTheEnvironment(t *testing.T) {
	dials := refusedDials(t)
	chdir(t, bareProject(t))
	t.Setenv(offlineEnv, "")

	var stdout, stderr bytes.Buffer
	err := fontAdd([]string{"Young Serif", "--as", "display", offlineFlag}, &stdout, &stderr)
	if err == nil {
		t.Fatal("the flag was accepted and the font was downloaded anyway")
	}
	if !strings.Contains(err.Error(), "Young Serif") {
		t.Errorf("%s did not refuse the download: %v", offlineFlag, err)
	}
	if strings.Contains(stdout.String(), "fetching") {
		t.Errorf("%s did not stop the fetch:\n%s", offlineFlag, stdout.String())
	}
	if n := dials.Load(); n != 0 {
		t.Errorf("%s let the font be fetched over %d connections", offlineFlag, n)
	}
}

// TestAWarmCacheStillBuildsOffline is the other half of the promise.
//
// Offline refuses to fetch, not to build: a machine that already has the library
// has everything the stylesheet needs, and a switch that failed there would be a
// switch nobody leaves on.
func TestAWarmCacheStillBuildsOffline(t *testing.T) {
	goTool(t)
	outsideTheWorkspace(t)
	t.Setenv(offlineEnv, "1")

	// A copy of the library that is already on this machine, written here rather
	// than borrowed from a sibling checkout: what is under test is that a
	// directory the go command can resolve without a network is accepted, and a
	// test that skips when the sibling is absent proves that on one machine.
	library := t.TempDir()
	writeFile(t, filepath.Join(library, "go.mod"), "module "+componentLibrary+"\n\ngo 1.25.0\n")
	writeFile(t, filepath.Join(library, "components", "button.go"), "package components\n")

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"),
		"module example.test/warm\n\ngo 1.25.0\n\nrequire "+componentLibrary+" v0.0.0\n\nreplace "+
			componentLibrary+" => "+filepath.ToSlash(library)+"\n")

	input, err := stylesheetInput(root)
	if err != nil {
		t.Fatalf("offline, a project whose component library is already on this machine did not build: %v", err)
	}
	if !strings.Contains(input, filepath.ToSlash(library)) {
		t.Errorf("the local component library is not what Tailwind reads:\n%s", input)
	}
}

// TestEveryOutboundCallIsDeclared is what keeps the switch from going stale.
//
// A switch is only as good as the list of things it switches. The three
// touchpoints were found by reading the tree once, and the next one will be
// added by somebody who has never read this file -- so the tree is read again on
// every run, and anything that reaches out and is not in [networkCalls] stops
// the build with its file and its line.
//
// It is a syntactic reading and it says so: it recognises the calls that open a
// socket in this program, not every conceivable one. What it buys is that the
// declaration cannot silently fall behind the code.
func TestEveryOutboundCallIsDeclared(t *testing.T) {
	found := scanOutboundCalls(t)

	declared := map[string]int{}
	for _, c := range networkCalls {
		// An entry with no gate is an entry somebody added to make this test
		// pass, which is the one way the inventory could become a list that
		// records the calls and answers nothing about them.
		if c.Gate == "" {
			t.Errorf("%s %s is declared without saying what stops it when offline", c.File, c.Call)
		}
		declared[c.File+" "+c.Call] += c.Times
	}

	for key, times := range found {
		if declared[key] != times {
			t.Errorf("%s reaches the network %d times and the inventory declares %d.\nDeclare it in networkCalls, with what stops it when offline.", key, times, declared[key])
		}
	}
	for key, times := range declared {
		if found[key] == 0 {
			t.Errorf("networkCalls declares %s %d times and there is no such call any more; drop the entry", key, times)
		}
	}
}

// scanOutboundCalls reads every source file of this module and answers the calls
// that reach out, keyed "<file> <call>".
func scanOutboundCalls(t *testing.T) map[string]int {
	t.Helper()

	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	found := map[string]int{}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// testdata holds source that is deliberately wrong, including a
			// violation fixture whose whole point is an ungated http.Get.
			if d.Name() == "testdata" || d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for call, times := range outboundCalls(file) {
			found[filepath.ToSlash(rel)+" "+call] += times
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// outboundCalls answers the calls in one file that can reach the network.
//
// Two shapes, because this program reaches out in two ways. It runs a program
// that fetches -- the go command, git, docker -- and it calls net/http. The HTTP
// half is only counted in files that import net/http, so a Get on a map or a Do
// on a queue is not mistaken for a request.
func outboundCalls(file *ast.File) map[string]int {
	usesHTTP := false
	for _, spec := range file.Imports {
		if spec.Path.Value == `"net/http"` {
			usesHTTP = true
		}
	}

	found := map[string]int{}
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "exec" &&
			(sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext") {
			if program, ok := firstStringArg(call); ok && fetchingPrograms[program] {
				found[fmt.Sprintf("Command(%q)", program)]++
			}
			return true
		}
		if usesHTTP && requestMethods[sel.Sel.Name] {
			found[sel.Sel.Name]++
		}
		return true
	})
	return found
}

// requestMethods are the net/http and net calls that put bytes on a socket.
var requestMethods = map[string]bool{
	"Get": true, "Head": true, "Post": true, "PostForm": true, "Do": true,
	"NewRequest": true, "NewRequestWithContext": true,
	"Dial": true, "DialContext": true, "DialTimeout": true,
}

// fetchingPrograms are the programs this one runs that download on their own
// account. Everything else it runs -- lsof, taskkill -- reads the machine.
var fetchingPrograms = map[string]bool{"go": true, "git": true, "docker": true}

// firstStringArg reads the program name out of an exec.Command call.
func firstStringArg(call *ast.CallExpr) (string, bool) {
	if len(call.Args) == 0 {
		return "", false
	}
	lit, ok := call.Args[0].(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	value, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return value, true
}

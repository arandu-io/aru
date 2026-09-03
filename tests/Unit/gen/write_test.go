package gen_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"testing"

	"github.com/arandu-io/aru/internal/gen"
)

// TestOnlyOneOfTwoWritesOfOnePathCreatesIt.
//
// Write asked whether the file was there and then wrote it, and between those
// two statements is where a second `aru make:migration` lands. Both runs read
// the same directory, both mint the same sequence, both find nothing at the
// path, and the second one replaces the first one's file -- reporting it as
// created, because from inside each run nothing was there.
//
// The number is what the test reads: a path may be created once. A run that did
// not create it has to say so, which is what turns into "already exists. Rerun
// with --force" instead of into silence.
func TestOnlyOneOfTwoWritesOfOnePathCreatesIt(t *testing.T) {
	const racers = 8

	root := t.TempDir()
	const path = "app/Models/Invoice.go"

	var (
		mu      sync.Mutex
		created []string
		start   sync.WaitGroup
		done    sync.WaitGroup
	)
	start.Add(1)
	for i := range racers {
		done.Add(1)
		go func() {
			defer done.Done()
			body := fmt.Appendf(nil, "package models\n\n// racer %d\n", i)
			start.Wait()
			written, _, err := gen.Write(root, []gen.File{{Path: path, Content: body}}, false)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("racer %d: %v", i, err)
				return
			}
			created = append(created, written...)
		}()
	}
	start.Done()
	done.Wait()

	if len(created) != 1 {
		t.Errorf("%d of %d runs report having created %s, and it can only have been created once: "+
			"the ones that did not create it overwrote whatever was there", len(created), racers, path)
	}
}

// TestWriteDoesNotReachThroughASymlinkStandingWhereTheFileGoes.
//
// The same gap, deterministically. Asking whether the file is there is a read of
// the path, and a dangling symlink answers "no such file" to that question and
// then swallows the write into whatever it points at -- so the generator reports
// having created app/Models/Invoice.go and the bytes are somewhere else
// entirely. Creating the file exclusively asks the one question that cannot be
// answered about a path that is already occupied.
func TestWriteDoesNotReachThroughASymlinkStandingWhereTheFileGoes(t *testing.T) {
	root := t.TempDir()
	const path = "app/Models/Invoice.go"

	link := filepath.Join(root, filepath.FromSlash(path))
	elsewhere := filepath.Join(root, "elsewhere.go")
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, link); err != nil {
		t.Skipf("this filesystem does not take a symlink: %v", err)
	}

	written, skipped, err := gen.Write(root, []gen.File{{Path: path, Content: []byte("package models\n")}}, false)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(written) != 0 {
		t.Errorf("Write reports having created %v, and the path was already taken", written)
	}
	if len(skipped) != 1 || skipped[0] != path {
		t.Errorf("Write skipped %v, want [%s]: a path it did not create is what --force is offered for", skipped, path)
	}
	if _, err := os.Stat(elsewhere); err == nil {
		t.Errorf("the bytes landed in %s, which is not the file the generator named", elsewhere)
	}
}

// TestForceDoesNotWriteThroughASymlink.
//
// --force reads the file, merges the custom blocks and replaces it, and every
// one of those three follows a link. So a symlink standing where a generated
// file goes turns --force into a write to wherever it points, with the custom
// blocks of that file carried into what lands there.
func TestForceDoesNotWriteThroughASymlink(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.go")
	const untouched = "package elsewhere\n"
	if err := os.WriteFile(outside, []byte(untouched), 0o644); err != nil {
		t.Fatal(err)
	}

	const path = "app/Models/Invoice.go"
	link := filepath.Join(root, filepath.FromSlash(path))
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, link); err != nil {
		t.Skipf("this filesystem does not take a symlink: %v", err)
	}

	if _, _, err := gen.Write(root, []gen.File{{Path: path, Content: []byte("package models\n")}}, true); err == nil {
		t.Error("--force accepted a path that is a symlink")
	}
	if body, err := os.ReadFile(outside); err != nil || string(body) != untouched {
		t.Errorf("--force wrote through the symlink into %s: %q", outside, body)
	}
}

// TestNoDirectoryOfTheGeneratedPathIsFollowedOutOfTheProject.
//
// One symlinked directory anywhere along the path is enough: MkdirAll follows it
// and the file is created on the other side, under a name that reads as if it
// were in the project. The bytes are outside it, and so is everything the same
// run writes below that directory.
func TestNoDirectoryOfTheGeneratedPathIsFollowedOutOfTheProject(t *testing.T) {
	for _, force := range []bool{false, true} {
		root := t.TempDir()
		outside := t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "app")); err != nil {
			t.Skipf("this filesystem does not take a symlink: %v", err)
		}

		const path = "app/Models/Invoice.go"
		if _, _, err := gen.Write(root, []gen.File{{Path: path, Content: []byte("package models\n")}}, force); err == nil {
			t.Errorf("force=%v: a symlinked directory was generated into", force)
		}
		if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
			t.Errorf("force=%v: the generator created %v outside the project root", force, entries)
		}
	}
}

// batch is what one `aru make:module` hands to Write: several files, in
// several directories, written in one call.
func batch() []gen.File {
	return []gen.File{
		{Path: "app/Models/Invoice.go", Content: []byte("package models\n")},
		{Path: "app/Policies/InvoicePolicy.go", Content: []byte("package policies\n")},
		{Path: "app/Services/InvoiceService.go", Content: []byte("package services\n")},
		{Path: "tests/Unit/Invoice_test.go", Content: []byte("package tests\n")},
	}
}

// block makes the directory of one file in the batch impossible to create, by
// occupying its name with a file. It is the deterministic failure: no
// permission bit to depend on, no error to inject, and it fails on exactly the
// file the test names.
func block(t *testing.T, root, path string) string {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(filepath.Dir(path)))
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// filesUnder lists every file in the tree, so a test can say what a failed run
// left behind rather than guess at where to look.
func filesUnder(t *testing.T, root string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, relErr := filepath.Rel(root, p)
			if relErr != nil {
				return relErr
			}
			found = append(found, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(found)
	return found
}

// TestABatchThatFailsAtTheNthFileLeavesTheProjectAsItFoundIt.
//
// One `aru make:module` is one batch of files, and it was written one file at a
// time with no way back. A failure on the fourth left the first three on disk,
// so rerunning the command reported them as already there and asked for --force
// to finish a job that had never started -- and what --force then merges into is
// the debris of the run that failed.
func TestABatchThatFailsAtTheNthFileLeavesTheProjectAsItFoundIt(t *testing.T) {
	files := batch()
	for n := range files {
		for _, force := range []bool{false, true} {
			root := t.TempDir()
			blocker := block(t, root, files[n].Path)

			_, _, err := gen.Write(root, files, force)
			if err == nil {
				t.Fatalf("n=%d force=%v: writing into %s succeeded", n, force, blocker)
			}

			want := []string{filepath.ToSlash(mustRel(t, root, blocker))}
			if got := filesUnder(t, root); !slices.Equal(got, want) {
				t.Errorf("n=%d force=%v: the failed batch left %v, and the project had %v", n, force, got, want)
			}
		}
	}
}

// TestAFailedBatchDoesNotLoseAFileItFound.
//
// The other half: --force replaces what is already there, and a batch that
// stops halfway had already replaced everything before the file it stopped on.
// The custom block is the part that is not recoverable by rerunning -- it is the
// hand-written code the generator promises to carry across.
func TestAFailedBatchDoesNotLoseAFileItFound(t *testing.T) {
	const kept = "package models\n\n// arandu:begin custom\nfunc Mine() {}\n// arandu:end custom\n"

	for _, force := range []bool{false, true} {
		root := t.TempDir()
		files := batch()

		existing := filepath.Join(root, filepath.FromSlash(files[0].Path))
		if err := os.MkdirAll(filepath.Dir(existing), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(existing, []byte(kept), 0o644); err != nil {
			t.Fatal(err)
		}
		block(t, root, files[2].Path)

		if _, _, err := gen.Write(root, files, force); err == nil {
			t.Fatalf("force=%v: the batch succeeded", force)
		}

		body, err := os.ReadFile(existing)
		if err != nil || string(body) != kept {
			t.Errorf("force=%v: %s holds %q after the batch failed, and held %q before it",
				force, files[0].Path, body, kept)
		}
	}
}

func mustRel(t *testing.T, base, path string) string {
	t.Helper()
	rel, err := filepath.Rel(base, path)
	if err != nil {
		t.Fatal(err)
	}
	return rel
}

// TestAGeneratedPathStaysUnderTheProjectRoot walks the forms a path can take
// when it is not the plain relative path the generator promises.
//
// Both separators are separators, on every platform. "..\\.." is one filename on
// Unix and two levels up on Windows, and a rule that reads the string
// differently depending on where it runs is a rule that holds on the machine it
// was tested on.
func TestAGeneratedPathStaysUnderTheProjectRoot(t *testing.T) {
	for _, path := range []string{
		"../escaped.go",
		"app/../../escaped.go",
		"./../escaped.go",
		"..",
		`..\..\escaped.go`,
		`app\..\..\escaped.go`,
		"/etc/arandu-escaped.go",
		`\etc\arandu-escaped.go`,
		`C:\arandu-escaped.go`,
		"c:/arandu-escaped.go",
		"",
	} {
		for _, force := range []bool{false, true} {
			parent := t.TempDir()
			root := filepath.Join(parent, "project")
			if err := os.MkdirAll(root, 0o755); err != nil {
				t.Fatal(err)
			}

			_, _, err := gen.Write(root, []gen.File{{Path: path, Content: []byte("package models\n")}}, force)
			if err == nil {
				t.Errorf("Write(%q, force=%v) was accepted", path, force)
			}

			var found []string
			_ = filepath.WalkDir(parent, func(p string, d os.DirEntry, err error) error {
				if err == nil && !d.IsDir() {
					found = append(found, p)
				}
				return nil
			})
			if len(found) != 0 {
				t.Errorf("Write(%q, force=%v) wrote %v", path, force, found)
			}
		}
	}
}

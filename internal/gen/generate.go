package gen

import (
	"bytes"
	"errors"
	"fmt"
	"go/format"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/template"
)

// File is one generated file.
type File struct {
	Path    string // relative to the project root
	Content []byte
}

// Generate produces every file of the module.
//
// It writes nothing: it returns the files, so the caller can show a diff, refuse
// to overwrite, or write them. A generator that writes as it goes cannot be
// tested against golden files, and cannot be run twice safely.
func Generate(m Module) ([]File, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}

	// The conventional tree, directory by directory. Each file lands where
	// somebody would look for it, and the file name is CamelCase for the same
	// reason -- it is what makes the project recognizable.
	var out []File

	for _, t := range []struct {
		path string
		tmpl string
	}{
		{filepath.Join("app", "Http", "Controllers", m.Entity()+"Controller.go"), controllerTemplate + controllerSessionTemplate},
		{filepath.Join("app", "Models", m.Entity()+".go"), modelTemplate},
		{filepath.Join("app", "Policies", m.Entity()+"Policy.go"), policyTemplate},
		{filepath.Join("app", "Services", m.Entity()+"Service.go"), serviceTemplate},
		{filepath.Join("app", "Http", "Requests", m.Entity()+"Request.go"), requestTemplate + requestRulesTemplate},
		// The skill an assistant reads when it meets this module.
		//
		// It is generated with the rest rather than written afterwards, and that
		// is the point: a description of a module written by hand stops being
		// true at the next field. This one is rendered from the same
		// specification the Go was rendered from, so the two cannot disagree,
		// and regenerating the module regenerates what says what it is.
		//
		// .agents/skills is the path the coding assistants read from -- Cursor,
		// Codex, Cline, Copilot, Gemini CLI and the rest all look there -- so
		// the file is read by whatever the project is being written with, and
		// there is one directory rather than a file per vendor.
		{filepath.Join(".agents", "skills", m.Resource(), "SKILL.md"), skillTemplate},
	} {
		content, err := render(filepath.Base(t.path), t.tmpl, m)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.path, err)
		}
		out = append(out, File{Path: t.path, Content: content})
	}

	// The migration goes through MigrationSpec, which is also what
	// `aru make:migration` and `aru make:model --migration` render: one shape of
	// migration file, whichever command asked for it.
	migration, err := RenderMigration(m.MigrationSpec())
	if err != nil {
		return nil, err
	}
	out = append(out, migration)

	// The test goes through RenderTest, which is what `aru make:test` renders
	// through: one shape of test file, whichever command asked for it.
	unit, err := RenderTest(m)
	if err != nil {
		return nil, err
	}
	out = append(out, unit)

	// The views, under resources/views/<plural>/, one per action that has a
	// screen.
	views := filepath.Join("resources", "views", m.Resource())
	for _, v := range []struct {
		name string
		tmpl string
	}{
		{"index", viewIndexTemplate},
		{"show", viewShowTemplate},
		// The two forms share their fields, and share them at generation time
		// rather than through @include: the create screen and the edit screen
		// take different data, and an included view receives the page's data
		// unchanged -- so one partial would assert one type and fail on the other.
		{"create", viewCreateTemplate + viewFieldsTemplate},
		{"edit", viewEditTemplate + viewFieldsTemplate},
	} {
		content, err := render(v.name+".kyse.go", v.tmpl, m)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", v.name, err)
		}
		out = append(out, File{Path: filepath.Join(views, v.name+".kyse.go"), Content: content})
	}

	return out, nil
}

// RenderTest produces the module's unit test.
//
// It takes the Module rather than a specification of its own, because the file
// is written entirely out of the module's names: the Model boundary it proves,
// the Service it constructs and the Policy it exercises. A struct carrying
// those again would be the same names with a second place to spell them
// differently. No field is read, so a caller holding the name and the project
// module path holds everything this needs.
//
// The file lands in tests/Unit rather than beside the controller. tests/Unit is
// for what is checked without booting and tests/Feature for what boots the
// application and makes a request. What this one checks -- that the service
// asks the Policy before it reaches the model, and that the policy denies an
// action nobody wrote a rule for -- needs neither a server nor a database.
//
// The name is <Entity>_test.go and not <Entity>Test.go. A file whose name does
// not end in _test.go is compiled into its package, so the test would ship
// inside the binary and its Test functions would run nowhere: no error, no
// warning, and a green build over a suite that was switched off.
func RenderTest(m Module) (File, error) {
	path := filepath.Join("tests", "Unit", m.Entity()+"_test.go")
	content, err := render(filepath.Base(path), testTemplate, m)
	if err != nil {
		return File{}, fmt.Errorf("%s: %w", path, err)
	}
	return File{Path: path, Content: content}, nil
}

// ModelParts is what `aru make:model` was asked to write besides the model.
//
// Each field is one file, and --all is every field set rather than a mode of its
// own: the command that writes four things and the command that writes one are
// the same code path with a different struct, so a part cannot behave
// differently depending on how it was asked for.
type ModelParts struct{ Migration, Factory, Seeder, Policy, Request bool }

// Everything is ModelParts with every part set, which is what --all means.
//
// It is the data side of a module and not the module: `aru make:module` writes
// the controller, the service, the views and the route wiring as well, and this
// writes what belongs to the entity itself.
func Everything() ModelParts {
	return ModelParts{Migration: true, Factory: true, Seeder: true, Policy: true, Request: true}
}

// GenerateModel produces the model, and the parts the flags asked for.
//
// It renders the same templates Generate does: a model written by make:model and
// a model written by make:module are the same bytes, because they are the same
// file. A second template would be a second shape of one thing.
//
// What it never writes is a service. A model generated on its own is the data
// shape and its query entry point; the use-case path that validates, authorizes
// and spends the Grant belongs to `aru make:module`.
func GenerateModel(m Module, parts ModelParts) ([]File, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}

	content, err := render(m.Entity()+".go", modelTemplate, m)
	if err != nil {
		return nil, err
	}
	out := []File{{Path: filepath.Join("app", "Models", m.Entity()+".go"), Content: content}}

	if parts.Migration {
		f, err := RenderMigration(m.MigrationSpec())
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if parts.Factory {
		fields := make([]FactoryField, 0, len(m.Fields))
		for _, f := range m.Fields {
			fields = append(fields, f.Factory())
		}
		f, err := RenderFactory(FactorySpec{
			Entity:       m.Entity(),
			Tenant:       m.Tenant,
			Fields:       fields,
			ModelsImport: m.ModelsImport(),
		})
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if parts.Seeder {
		f, err := RenderSeeder(SeederSpec{Entity: m.Entity()})
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}

	// The policy and the request are rendered from the same templates
	// `aru make:module` renders, for the reason the model is: a policy written
	// by one command and a policy written by the other would be two shapes of
	// one file, and the second one to change would be the one nobody noticed.
	for _, t := range []struct {
		want bool
		path string
		tmpl string
	}{
		{parts.Policy, filepath.Join("app", "Policies", m.Entity()+"Policy.go"), policyTemplate},
		{parts.Request, filepath.Join("app", "Http", "Requests", m.Entity()+"Request.go"), requestTemplate + requestRulesTemplate},
	} {
		if !t.want {
			continue
		}
		content, err := render(filepath.Base(t.path), t.tmpl, m)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", t.path, err)
		}
		out = append(out, File{Path: t.path, Content: content})
	}
	return out, nil
}

// errModulePath is returned when the project module path is missing, which is
// the one input the generator cannot infer.
var errModulePath = fmt.Errorf("the project module path is required")

// render turns a template into a file.
//
// One function, not two. A second renderer without the FuncMap would leave
// `quote` -- the second lock on anything from a specification that lands inside
// a Go string literal -- defined on a function nobody calls, with the first lock
// in the spec validator carrying it alone.
//
// The data is `any` rather than Module because the granular commands --
// make:controller, make:middleware, make:request, make:migration, make:factory,
// make:seeder, make:enum -- render their own specifications through this exact
// function. One renderer means one gofmt pass, one set of template functions and
// one error message when a template does not parse.
func render(name, tmpl string, data any) ([]byte, error) {
	t := template.New(name).Funcs(template.FuncMap{
		"lower": strings.ToLower,
		"join":  strings.Join,
		// quote is the second lock. The spec validator is the first, and it
		// says why; this one holds even if a future field forgets to validate.
		"quote": strconv.Quote,
	})

	// A view template is rendered with <% %> instead of {{ }}.
	//
	// The view it produces is kyse, and kyse interpolates with {{ }} -- the same
	// delimiters text/template uses. Without the swap, `{{ .Name }}` in the
	// generated view is read as an action of the generator, and generation fails
	// on markup that is correct.
	view := strings.HasSuffix(name, ".kyse.go")
	if view {
		t = t.Delims("<%", "%>")
	}

	t, err := t.Parse(tmpl)
	if err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	if err := t.Execute(&buf, data); err != nil {
		return nil, err
	}

	// Only real Go is formatted. A .kyse.go is a view: it ends in .go so the
	// build tag can exclude it, and everything below the package clause is
	// markup that gofmt would refuse.
	if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, ".kyse.go") {
		return buf.Bytes(), nil
	}

	// gofmt the output rather than trusting the template's indentation. A
	// generator that emits unformatted Go makes every project fail its own CI on
	// the first run.
	formatted, err := format.Source(buf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("%s does not parse -- this is a bug in the template: %w\n%s", name, err, numbered(buf.String()))
	}
	return formatted, nil
}

// customBlock matches the region a regeneration must preserve.
//
// This is the escape hatch: whatever is outside the standard shape is written in
// Go, inside the markers, and survives regeneration. Without it the
// generator is a one-time tool -- nobody regenerates a file that eats their work.
var customBlock = regexp.MustCompile(`(?s)// arandu:begin custom\n(.*?)// arandu:end custom`)

// Merge carries the custom blocks of the existing file into the newly generated
// one, in order.
//
// Blocks are matched by position, not by name, which is the honest limitation:
// reordering the generated file would shuffle them. That is why the marker
// appears once per file, at the end, where new blocks are appended rather than
// inserted.
func Merge(existing, generated []byte) []byte {
	old := customBlock.FindAllSubmatch(existing, -1)
	if len(old) == 0 {
		return generated
	}

	i := 0
	return customBlock.ReplaceAllFunc(generated, func(match []byte) []byte {
		if i >= len(old) {
			return match
		}
		body := old[i][1]
		i++
		return []byte("// arandu:begin custom\n" + string(body) + "// arandu:end custom")
	})
}

// Write writes the files, preserving custom blocks in the ones that already
// exist. It returns what it wrote and what it skipped.
//
// Without --force a file is created exclusively, in one operation, rather than
// looked for and then written. Looking first answers about the moment of the
// look: a second run of the same command reads the same directory, mints the
// same name, finds nothing there and replaces the first run's file -- reporting
// it as created, because from inside each run nothing was there. It is also what
// lets a symlink standing on the path swallow the write, since asking whether
// the file is there follows the link and answers about its target.
//
// With --force the existing file is read, merged and replaced, which is the
// whole of what --force means.
//
// The batch is one unit. A command generates several files and a failure on the
// fourth used to leave the first three behind, so the rerun found them, called
// them already there and asked for --force to finish a job that had never
// started -- and what --force then merged into was the debris of the failed run.
// So a call that returns an error puts back what it found: the files it created
// are removed, the ones it replaced are restored to their bytes, and the
// directories it made are gone.
func Write(root string, files []File, force bool) (written, skipped []string, err error) {
	var trail []step
	written, skipped, err = write(root, files, force, &trail)
	if err != nil {
		return nil, nil, errors.Join(err, revert(trail))
	}
	sort.Strings(written)
	sort.Strings(skipped)
	return written, skipped, nil
}

// step is one change to the project, and what it takes to undo it.
type step struct {
	path     string // absolute
	previous []byte // what was there before, when something was
	replaced bool
	dir      string // the topmost directory this step created, if any
}

func write(root string, files []File, force bool, trail *[]step) (written, skipped []string, err error) {
	for _, f := range files {
		path, err := resolveWithin(root, f.Path)
		if err != nil {
			return written, skipped, err
		}

		undo := step{path: path, dir: firstMissing(root, filepath.Dir(path))}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			// The directory was not made, but an outer one on the way to it may
			// have been.
			*trail = append(*trail, step{dir: undo.dir})
			return written, skipped, err
		}

		if !force {
			created, err := createExclusively(path, f.Content)
			if err != nil {
				*trail = append(*trail, step{dir: undo.dir})
				return written, skipped, err
			}
			if !created {
				skipped = append(skipped, f.Path)
				continue
			}
			*trail = append(*trail, undo)
			written = append(written, f.Path)
			continue
		}

		// --force reads the file, merges its custom blocks and replaces it, and
		// each of those three follows a link. What stands here has to be the
		// generated file itself.
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			*trail = append(*trail, step{dir: undo.dir})
			return written, skipped, fmt.Errorf("%s is a symlink: --force replaces a generated file, and following one writes outside the project", f.Path)
		}

		content := f.Content
		if existing, readErr := os.ReadFile(path); readErr == nil {
			// The custom blocks are the part of an existing file that rerunning
			// the command cannot produce again, so they are also what a failed
			// batch must not take with it.
			content = Merge(existing, f.Content)
			undo.previous, undo.replaced = existing, true
		}
		*trail = append(*trail, undo)
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return written, skipped, err
		}
		written = append(written, f.Path)
	}
	return written, skipped, nil
}

// revert undoes the trail, most recent first.
func revert(trail []step) error {
	var errs []error
	for i := len(trail) - 1; i >= 0; i-- {
		s := trail[i]
		switch {
		case s.replaced:
			if err := os.WriteFile(s.path, s.previous, 0o644); err != nil {
				errs = append(errs, fmt.Errorf("putting %s back: %w", s.path, err))
			}
		case s.path != "":
			if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, fmt.Errorf("removing %s: %w", s.path, err))
			}
		}
		// Everything under a directory this call created came from this call,
		// which is why removing it whole is removing only its own work.
		if s.dir != "" {
			if err := os.RemoveAll(s.dir); err != nil {
				errs = append(errs, fmt.Errorf("removing %s: %w", s.dir, err))
			}
		}
	}
	return errors.Join(errs...)
}

// firstMissing returns the outermost directory of dir that does not exist yet,
// which is everything MkdirAll is about to create. It is the only way to know
// afterwards: MkdirAll reports whether it succeeded, not what it made.
func firstMissing(root, dir string) string {
	missing := ""
	for p := filepath.Clean(dir); len(p) > len(filepath.Clean(root)); p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil {
			break
		}
		missing = p
	}
	return missing
}

// resolveWithin turns one generated path into the absolute path it is written
// at, refusing anything that would land outside root.
//
// There are two ways out of a directory and they are answered by different
// things. A path that climbs is answered by reading the path: [filepath.Join]
// cleans "app/../.." into a directory above the root and says nothing about it,
// so the elements are checked before they are joined. A symlinked directory is
// answered only by the filesystem: the name stays inside the project and
// MkdirAll follows the link, so every directory on the way is looked at without
// following it.
//
// The last element is not checked here. Both write paths already decide what to
// do with an occupied one -- a create that cannot be reached through a link, and
// a --force that refuses a symlink -- and they differ, because a file that is
// already there is what --force is offered for.
func resolveWithin(root, rel string) (string, error) {
	parts, err := pathElements(rel)
	if err != nil {
		return "", err
	}

	path := root
	for _, part := range parts[:len(parts)-1] {
		path = filepath.Join(path, part)
		info, err := os.Lstat(path)
		if err != nil {
			// Nothing here yet, so nothing below it either.
			break
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%s: %s is a symlink, and generating through it writes outside the project", rel, part)
		}
	}
	return filepath.Join(root, filepath.Join(parts...)), nil
}

// pathElements splits a generated path into its elements, refusing anything
// that is not a plain relative path.
//
// Both separators separate, on every platform. A generated path is written with
// forward slashes, and a backslash reaches this from input that was built on
// Windows, where it is a separator -- so "..\.." would be one filename on Unix
// and two levels up on Windows, and a rule that reads the same path differently
// depending on where it runs holds only on the machine it was tested on. Same
// for a volume: "C:\x" is absolute where it means something.
func pathElements(rel string) ([]string, error) {
	if rel == "" {
		return nil, errors.New("a generated file with no path")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, `\`) ||
		(len(rel) > 1 && rel[1] == ':') {
		return nil, fmt.Errorf("%s is not a relative path, and generated files are written under the project root", rel)
	}

	var parts []string
	for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == "." {
			continue
		}
		if part == ".." {
			return nil, fmt.Errorf("%s climbs out of the project root", rel)
		}
		parts = append(parts, part)
	}
	if len(parts) == 0 {
		return nil, fmt.Errorf("%s names no file", rel)
	}
	return parts, nil
}

// createExclusively writes the file only if the path is free, and reports
// whether it was. A path already taken is not an error: it is what --force is
// offered for, and the caller says so naming every file at once.
func createExclusively(path string, content []byte) (bool, error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if os.IsExist(err) {
			return false, nil
		}
		return false, err
	}
	if _, err := file.Write(content); err != nil {
		return false, errors.Join(err, file.Close())
	}
	return true, file.Close()
}

func numbered(s string) string {
	var b strings.Builder
	for i, line := range strings.Split(s, "\n") {
		fmt.Fprintf(&b, "%4d| %s\n", i+1, line)
	}
	return b.String()
}

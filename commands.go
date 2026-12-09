package main

import (
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/arandu-io/aru/internal/gen"
	"github.com/arandu-io/aru/internal/lsp"
)

// command is one CLI entry. The list is a slice, not a map: the order of the
// help output is part of the interface, and a map would shuffle it on every run.
type command struct {
	name  string
	usage string
	desc  string
	// help is the longer explanation, for a command whose usage line is not the
	// whole answer. Most leave it empty, and the one that fills it fills it from
	// the strings its own refusals are written from rather than from a second
	// copy written for this field.
	help string
	run  func(args []string, stdout, stderr io.Writer) error
}

// commands is the whole CLI surface. Everything listed here runs, because an
// empty command that pretends to work is worse than one that says it does not.
var commands = []command{
	{
		name:  "key:generate",
		usage: "aru key:generate",
		desc:  "generate the 32-byte APP_KEY",
		run:   keyGenerate,
	},
	{
		name:  "serve",
		usage: "aru serve [-- flags for the application]",
		desc:  "build the views and run the application, once, without watching",
		run:   serve,
	},
	{
		name:  "migrate",
		usage: "aru migrate",
		desc:  "apply the migrations collected from the registered modules",
		run:   delegate("migrate"),
	},
	{
		name:  "migrate:rollback",
		usage: "aru migrate:rollback",
		desc:  "undo the last batch of migrations",
		run:   delegate("migrate:rollback"),
	},
	{
		name:  "migrate:status",
		usage: "aru migrate:status",
		desc:  "show which migrations ran, and in which batch",
		run:   delegate("migrate:status"),
	},
	{
		name:  "migrate:fresh",
		usage: "aru migrate:fresh",
		desc:  "roll everything back and migrate again (development only)",
		run:   delegate("migrate:fresh"),
	},
	{
		name:  "schedule:list",
		usage: "aru schedule:list",
		desc:  "list the scheduled tasks, with the next run of each",
		run:   delegate("schedule:list"),
	},
	{
		name:  "schedule:run",
		usage: "aru schedule:run <id> [--tenant=<id>]",
		desc:  "run one scheduled task now, on the same path the scheduler uses",
		run:   delegate("schedule:run"),
	},
	// The queue family, in three groups: the workers, the jobs that gave up, and
	// the batches. Every one of them forwards, because every one of them reads
	// or writes a table the application owns -- the failed job list, the batch
	// list, the queue itself -- and a separately compiled CLI has no connection
	// to any of them.
	//
	// A project registers them in its own dispatcher. One that does not answers
	// with the list of what it does know, which is the honest failure: the
	// alternative is `aru queue:retry` reporting success against a job it never
	// reached.
	{
		// queue:work, the conventional name. What the person types is the
		// half that needs parity -- the string handed to the project binary is
		// an internal protocol and promises nothing to anyone, so it stays as it
		// is and no project generated before today stops working.
		name:  "queue:work",
		usage: "aru queue:work [--queue=default] [--workers=4]",
		desc:  "drain a job queue; the same image with another argument",
		run:   delegate("work"),
	},
	{
		name:  "queue:listen",
		usage: "aru queue:listen [<connection>] [--queue=default]",
		desc:  "drain a queue in a child process, restarted after each job",
		run:   delegate("queue:listen"),
	},
	{
		name:  "queue:restart",
		usage: "aru queue:restart",
		desc:  "ask every running worker to stop after its current job",
		run:   delegate("queue:restart"),
	},
	{
		name:  "queue:pause",
		usage: "aru queue:pause <connection:queue> [--for=30m]",
		desc:  "stop workers taking jobs off a queue, without stopping them",
		run:   delegate("queue:pause"),
	},
	{
		name:  "queue:resume",
		usage: "aru queue:resume <connection:queue>",
		desc:  "let workers take jobs off a paused queue again",
		run:   delegate("queue:resume"),
	},
	{
		name:  "queue:clear",
		usage: "aru queue:clear [<connection>] [--queue=default] [--force]",
		desc:  "delete every job waiting on a queue, after confirming",
		run:   delegate("queue:clear"),
	},
	{
		name:  "queue:monitor",
		usage: "aru queue:monitor <connection:queue>... [--max=1000]",
		desc:  "report how many jobs are waiting on each queue named",
		run:   delegate("queue:monitor"),
	},
	{
		// The dead letter list, and the five commands that are the whole reason
		// it is not a table nobody touches: without them the only way out of a
		// failed job is SQL by hand.
		name:  "queue:failed",
		usage: "aru queue:failed --tenant=<id>",
		desc:  "list the jobs that gave up, with why each one did",
		run:   delegate("queue:failed"),
	},
	{
		name:  "queue:retry",
		usage: "aru queue:retry --tenant=<id> [<id>...] [--queue=default]",
		desc:  "put failed jobs back in line, by id or by queue",
		run:   delegate("queue:retry"),
	},
	{
		name:  "queue:forget",
		usage: "aru queue:forget --tenant=<id> <id>",
		desc:  "delete one failed job",
		run:   delegate("queue:forget"),
	},
	{
		name:  "queue:flush",
		usage: "aru queue:flush --tenant=<id> [--hours=24]",
		desc:  "delete the failed jobs, keeping the recent ones",
		run:   delegate("queue:flush"),
	},
	{
		name:  "queue:prune-failed",
		usage: "aru queue:prune-failed --tenant=<id> [--hours=24]",
		desc:  "delete the failed jobs past the retention, on a schedule",
		run:   delegate("queue:prune-failed"),
	},
	{
		name:  "queue:retry-batch",
		usage: "aru queue:retry-batch --tenant=<id> <batch>",
		desc:  "put the failed jobs of one batch back in line",
		run:   delegate("queue:retry-batch"),
	},
	{
		name:  "queue:prune-batches",
		usage: "aru queue:prune-batches --tenant=<id> [--hours=24] [--unfinished=0] [--cancelled=0]",
		desc:  "delete the stale rows from the batch list",
		run:   delegate("queue:prune-batches"),
	},
	{
		name:  "test",
		usage: "aru test [--list [--json]] [--e2e] [--smoke] [--shard=i/n] [--driver=cdp] [--browser=chromium] [flags for go test]",
		desc:  "run the project's tests with go test, or with --e2e the journeys in tests/E2E, or list them with --list",
		help:  testHelp,
		run:   runTests,
	},
	{
		name:  "e2e:record",
		usage: e2eRecordUsage,
		desc:  "record a journey in Chrome and write it as a test in tests/E2E",
		help:  e2eRecordHelp,
		run:   e2eRecord,
	},
	{
		name:  "e2e:explain",
		usage: e2eExplainUsage,
		desc:  "read a failed journey's trace and say what most probably broke it",
		help:  e2eExplainHelp,
		run:   e2eExplain,
	},
	{
		name:  "e2e:install-browsers",
		usage: e2eInstallUsage,
		desc:  "install what the project's browser drivers need, or name the browser the native one uses",
		help:  e2eInstallHelp,
		run:   e2eInstallBrowsers,
	},
	{
		name:  "build",
		usage: "aru build [--docker] [--tag=<name:version>] [--version=v1.2.3] [--output=bin/app] [--skip-views]",
		desc:  "compile one static binary, with its checksum, or a container image",
		run:   build,
	},
	{
		name:  "native:run",
		usage: "aru native:run [-server addr] [-dark]",
		desc:  "build the native application and open its window",
		run:   nativeRun,
	},
	{
		name:  "native:dev",
		usage: "aru native:dev [-server addr] [-dark]",
		desc:  "rebuild the native application and reopen it on every change",
		help: `Most edits do not go through here. A native application draws for a
server, so a handler, a value, a validation rule or a policy changes on the
server side and the next screen the application asks for is already different,
with nothing rebuilt. This loop is for the screens themselves, under cmd/native.

There is no hot reload, here or anywhere in Go: a running binary does not take
new code. What this does is make the loop short -- notice, rebuild, replace the
window.`,
		run: nativeDev,
	},
	{
		name: "native:build",
		usage: "aru native:build [-target os/arch] [-output path] [-name text] [-appid id] [-version 1.0.0.1] " +
			"[-icon image] [-icon-background #rrggbb] [-icon-dark image] [-icon-dark-background #rrggbb] [-package] [-signkey path] [-signpass secret] [-android-lib path] [-ios-lib path] " +
			"[-target-sdk 36] [-bundle] [-arch arm64,arm] " +
			"[-google-services file] [-placeholder name=value] [-x] | -list",
		desc: "compile the native application for one platform",
		run:  nativeBuild,
	},
	{
		name:  "native:icons",
		usage: nativeIconsUsage,
		desc:  "draw the icons of every platform, light and dark, from one image",
		help:  nativeIconsHelp,
		run:   nativeIcons,
	},
	{
		// route:list, the conventional name, for the same reason as
		// queue:work above.
		name:  "route:list",
		usage: "aru route:list",
		desc:  "list the registered routes, by module",
		run:   delegate("routes"),
	},
	{
		name:  "db:seed",
		usage: "aru db:seed [<Name>] [flags for the seeder]",
		desc:  "run the seeders in database/seeders (DatabaseSeeder by default)",
		run:   delegate("db:seed"),
	},
	{
		// It forwards for the same reason migrate does: what a module offers a
		// project is declared by the module, and the list of modules exists only
		// inside the application. A CLI compiled separately would have to guess
		// it, and would be wrong in the first project that registers one
		// conditionally.
		name:  "vendor:publish",
		usage: "aru vendor:publish [--tag=<tag>] [--apply] [--force]",
		desc:  "show what the registered modules would publish into the project, and write it",
		help:  vendorPublishHelp,
		run:   delegate("vendor:publish"),
	},
	{
		// It forwards for the reason vendor:publish does: the documents come
		// from the swagger modules the application registered, and only the
		// application knows them. The binary answers openapi:export, and
		// --check is what makes it compare instead of write.
		name:  "openapi:check",
		usage: "aru openapi:check [flags for openapi:export]",
		desc:  "fail when a committed OpenAPI contract differs from the one the route table produces",
		help:  openAPICheckHelp,
		run:   delegate("openapi:export", "--check"),
	},
	{
		// It runs here rather than forwarding, unlike vendor:publish beside it:
		// where a skill comes from is the skeleton this binary pins and the
		// modules go.mod requires, and both are read off the disk without
		// asking the application anything.
		name:  "skills:sync",
		usage: "aru skills:sync [--apply] [--force]",
		desc:  "show how the project's skills differ from the skeleton's and its modules', and bring them in step",
		help:  skillsSyncHelp,
		run:   skillsSync,
	},
	{
		name:  "dev",
		usage: "aru dev [-- flags for the application]",
		desc:  "build the views, run the application, and restart it on every change",
		run:   dev,
	},
	{
		name:  "lsp",
		usage: "aru lsp",
		desc:  "serve Kyse diagnostics and completion, the project map and its navigation to an editor",
		run:   runLSP,
	},
	{
		// The second server beside lsp: the same analyses, for an assistant
		// rather than an editor, and one generator it may run on request.
		name:  "mcp",
		usage: mcpUsage,
		desc:  "serve the doctor, the project map, the implementation contract and the generators to an assistant over MCP",
		help:  mcpHelp,
		run:   runMCP,
	},
	{
		name:  "model:build",
		usage: "aru model:build [--check]",
		desc:  "write the query beside every entity, and refresh the factories it keeps",
		run:   modelBuild,
	},
	{
		name:  "view:build",
		usage: "aru view:build",
		desc:  "compile templates, CSS and JavaScript bundles without Node or npm",
		run:   viewBuild,
	},
	{
		name: "font:add",
		usage: `aru font:add "Young Serif" --as display [--weight 400..700] [--subset latin,latin-ext]` + "\n" +
			`       aru font:add --file ./Arandu.woff2 --family "Arandu" --as display [--metrics-from ./Arandu.ttf]`,
		desc: "vendor a font into the project, from the catalogue or from a file of your own",
		help: fontAddHelp,
		run:  fontAdd,
	},
	{
		name:  "font:search",
		usage: "aru font:search [query] [--category serif] [--variable] [--limit 25|--all]",
		desc:  "browse the catalogue: what exists, its weights and its licence",
		run:   fontSearch,
	},
	{
		name:  "font:info",
		usage: `aru font:info "Young Serif"`,
		desc:  "one family in full: weights, axes, scripts, who drew it",
		run:   fontInfo,
	},
	{
		name:  "font:list",
		usage: "aru font:list",
		desc:  "show the vendored faces, their licences and what they weigh",
		run:   fontList,
	},
	{
		name:  "font:remove",
		usage: "aru font:remove <display|body>",
		desc:  "drop a vendored face and fall back to the system stack",
		run:   fontRemove,
	},
	{
		name:  "new",
		usage: "aru new <name> [--module github.com/you/name]",
		desc:  "create a new project from the skeleton",
		run:   newProject,
	},
	{
		name:  "make:module",
		usage: makeModuleUsage,
		desc:  "generate a full module: Model-backed entity, policy, service, request, controller, migration, screens, tests",
		run:   makeModule,
	},
	{
		name:  "generate",
		usage: "aru generate <spec.yaml> [--check] [--dry-run] [--force]",
		desc:  "generate a module from a specification; the model writes the spec, never the Go",
		run:   generate,
	},
	{
		name:  "schema",
		usage: "aru schema [--output module.schema.json]",
		desc:  "print the JSON Schema a specification is written against",
		run:   schemaCommand,
	},
	// The granular family, in the order a migration uses them: the model first,
	// because in Go the struct is the schema, then the request, the controller
	// and what surrounds them. They are read together in `aru help`, and they are
	// what somebody porting one class at a time types on the first day.
	{
		name:  "make:model",
		usage: makeModelUsage,
		desc:  "generate the entity, and the migration, factory, seeder, policy and request the flags ask for",
		run:   makeModel,
	},
	{
		name:  "make:service",
		usage: makeServiceUsage,
		desc:  "generate the service of an existing entity, with one use case that validates, authorizes and persists",
		run:   makeService,
	},
	{
		name:  "make:resource",
		usage: makeResourceUsage,
		desc:  "generate the JSON Resource of an existing entity: the fields it answers with, and its collection",
		run:   makeResource,
	},
	{
		name:  "make:notification",
		usage: makeNotificationUsage,
		desc:  "generate a notification: the channels it travels by and the message each one sends",
		run:   makeNotification,
	},
	{
		name:  "make:client",
		usage: makeClientUsage,
		desc:  "generate the client of an external system: config, interface, the client, a fake and the test",
		run:   makeClient,
	},
	{
		name:  "make:mcp-tool",
		usage: makeMCPToolUsage,
		desc:  "generate a tool of the application's MCP server, calling a service as who is asking",
		run:   makeMCP(gen.MCPTool, makeMCPToolUsage),
	},
	{
		name:  "make:mcp-resource",
		usage: makeMCPResourceUsage,
		desc:  "generate a resource of the application's MCP server, read through a service",
		run:   makeMCP(gen.MCPResource, makeMCPResourceUsage),
	},
	{
		name:  "make:mcp-prompt",
		usage: makeMCPPromptUsage,
		desc:  "generate a prompt of the application's MCP server",
		run:   makeMCP(gen.MCPPrompt, makeMCPPromptUsage),
	},
	{
		name:  "make:migration",
		usage: makeMigrationUsage,
		desc:  "generate one migration: a table, or columns added to one",
		run:   makeMigration,
	},
	{
		name:  "make:controller",
		usage: makeControllerUsage,
		desc:  "generate one controller, in the flat app/Http/Controllers package",
		run:   makeController,
	},
	{
		name:  "make:middleware",
		usage: "aru make:middleware <Name> [--force] [--dry-run]",
		desc:  "generate one middleware, as the net/http signature every Go server takes",
		run:   makeMiddleware,
	},
	{
		name:  "make:request",
		usage: `aru make:request <Name> [--fields "reference:string!,total:money!"] [--force] [--dry-run]`,
		desc:  "generate one input contract with the Rules of its fields; authorization stays in the Policy",
		run:   makeRequest,
	},
	{
		name:  "make:factory",
		usage: makeFactoryUsage,
		desc:  "generate the factory of an entity, with the fields read off its model",
		run:   makeFactory,
	},
	{
		name:  "make:seeder",
		usage: makeSeederUsage,
		desc:  "generate one seeder, for the registry in database/seeders",
		run:   makeSeeder,
	},
	{
		name:  "make:job",
		usage: makeJobUsage,
		desc:  "generate a background job: the payload it carries and the handler that runs it",
		run:   makeJob,
	},
	{
		name:  `make:mail`,
		usage: makeMailUsage,
		desc:  "generate a mailable and the two views it renders, HTML and plain text",
		run:   makeMail,
	},
	{
		name:  "make:command",
		usage: makeCommandUsage,
		desc:  "generate a console command, in app/Console/Commands",
		run:   makeCommand,
	},
	{
		name:  "make:listener",
		usage: makeListenerUsage,
		desc:  "generate an event listener, in app/Listeners",
		run:   makeListener,
	},
	{
		name:  "make:event",
		usage: makeEventUsage,
		desc:  "generate a domain event, stored in the outbox by the write that caused it",
		run:   makeEvent,
	},
	{
		name:  "make:enum",
		usage: makeEnumUsage,
		desc:  "generate a closed set of values, with the Scan/Value pair the column needs",
		run:   makeEnum,
	},
	{
		name:  "make:policy",
		usage: makePolicyUsage,
		desc:  "generate a policy for an existing entity",
		run:   makePolicy,
	},
	{
		name:  "make:test",
		usage: "aru make:test <Name> [--force] [--dry-run]",
		desc:  "generate the unit test of an existing entity, in tests/Unit",
		run:   makeTest,
	},
	{
		name:  "make:e2e",
		usage: makeE2EUsage,
		desc:  "generate an end-to-end journey in tests/E2E, behind the e2e tag",
		run:   makeE2E,
	},
	{
		name:  "make:contract",
		usage: makeContractUsage,
		desc:  "generate the contract test of one operation of the exported OpenAPI document, in tests/Contract",
		run:   makeContract,
	},
	{
		name:  "trace",
		usage: "aru trace [<request_id>] [--host http://127.0.0.1:8080] [--secret=<secret>] [--json]",
		desc:  "reconstruct a request in the terminal, from the running application",
		run:   trace,
	},
	{
		// It reads the source rather than the running project, which is the one
		// difference from route:list worth knowing before typing it: a screen
		// that hands out permissions has to be able to offer the ones belonging
		// to modules the application has not wired yet.
		name:  "action:list",
		usage: "aru action:list [--module=<name>]",
		desc:  "list the actions the source declares, with the constant and the line of each",
		run:   actionList,
	},
	{
		// Read from the framework's source like action:list reads the
		// project's: whether a name is an alias of a component's or the
		// framework's own is a fact about the release go.mod requires.
		name:  "imports:catalog",
		usage: "aru imports:catalog [--json] | --fix [--apply]",
		desc:  "print the import path each exported framework symbol should be named by, or rewrite the project's imports to it",
		run:   importsCatalog,
	},
	{
		// The inventory, next to the two commands that read a running project:
		// route:list says what answers, trace says what one request did, and this
		// says what the application is configured and wired with -- read from
		// the tree, because no project's binary answers it.
		name:  "about",
		usage: "aru about [--only=<section>]",
		desc:  "report what the project is configured and wired with: versions, drivers, modules",
		run:   about,
	},
	{
		name:  "doctor",
		usage: "aru doctor [--strict] [--profile=performance] [--baseline=<file> [--write-baseline]] | --list",
		desc:  "check that the project honors the framework contracts",
		help:  doctorHelp,
		run:   runDoctor,
	},
}

// vendorPublishHelp is the body `aru vendor:publish --help` prints, under the
// usage line.
//
// It names the six tags and the two modes because both are closed sets: a
// seventh tag does not arrive by demand, and there is no third thing the
// command can do. Everything else about a publication -- which modules offer
// one, where each file lands -- is the application's answer, and this command
// is the way to ask it.
const vendorPublishHelp = `Nothing is written until --apply. Without it the command reads the registered
modules, works out what each file would become, and prints the list: create,
update, unchanged, conflict. Running it twice writes nothing the second time.

A conflict is a file that was changed outside its arandu:begin custom markers,
or that this mechanism never wrote. It is reported and left alone. --force
publishes over one, and even then the custom blocks are carried forward: what
--force gives up is the edit made outside them.

--tag takes one of six, and there are no others:

    view          a page or a layout the project is meant to edit
    component     a piece a view composes
    config        configuration the project owns once it is published
    migration     a schema change the project applies and keeps
    translation   a catalogue of sentences
    asset         a file served as it is: an image, a font, a stylesheet`

// testHelp is the body `aru test --help` prints, under the usage line.
const testHelp = `Without a flag of its own it runs go test ./... from the project root. The
journeys carry the build tag e2e, so they are not part of it.

--e2e runs go test -tags e2e ./tests/E2E/... and nothing else: the journeys
boot the server over a database of their own and drive a real browser.

--smoke runs the journeys whose names start with TestSmoke, the ones a pull
request runs; the rest run at night. It sets -run itself.

--shard=i/n lists the tests the run would execute, sorts them by package and
name, and runs every n-th one from the i-th, so n machines share one suite
without two of them running the same test.

--driver=<name> and --browser=<engine> choose the driver the journeys launch
and its engine (chromium, firefox, webkit), exported as ARANDU_E2E_DRIVER and
ARANDU_E2E_BROWSER. Either one implies --e2e. A bare --browser is the old name
of --e2e and still runs tests/E2E.

Every other flag -- -run, -race, -v, -count -- is handed to go test as it is,
and a -tags of yours is joined with e2e rather than replaced.

--list prints every test of the project and runs nothing: it reads the Go
sources, so a build that is broken is listed too. Each test is a func TestX
taking *testing.T in a _test.go file, with its layer (Unit, Feature, Contract,
E2E, Conformance, or Other for a test outside those directories), package,
file, line, the tags -tags needs for its file, and the t.Run subtests whose
name is a string literal. It takes no other flag. go test's own -list is
written -list=<regexp>.

--list --json prints the same as one JSON object, for an editor to read:

  version     1. It changes only when a field is removed, renamed or changes
              meaning; a new field leaves it as it is, so ignore what you do
              not know
  module      the module path go.mod declares
  layers      every layer a test can be in, in the order tests are sorted:
              objects of name, dir (relative to the module root, empty for
              Other) and tag (the build tag the layer's files carry, or empty)
  tests       every top-level test, sorted by layer, file and line: objects of
                layer       the name of its layer
                package     the import path go test reports
                file        relative to the module root, with forward slashes
                line        the 1-based line of its func keyword
                name        the function name -run matches
                constraint  the file's //go:build expression, or empty
                tags        what -tags needs: the tags the constraint names
                            that are not negated and are not an operating
                            system, architecture, compiler, cgo or Go version
                subtests    objects of name (the full name go test reports,
                            TestX/sub/inner, spaces as underscores, a repeat
                            numbered #01) and line, depth first
  unreadable  every test file the parser refused: objects of file and error

Arrays are never null, and a field that has no value is an empty string.`

// openAPICheckHelp is the body `aru openapi:check --help` prints, under the
// usage line.
const openAPICheckHelp = `It runs the application's binary as openapi:export --check, which the
arandu-swagger module adds: every document the swagger module exports is
generated from the route table and compared with docs/contracts/<name>.openapi.json.
Nothing is written, and a difference fails the command. aru openapi:export,
which goes to the binary as it is, writes the files.

Any other flag is handed to openapi:export as it is.`

func lookup(name string) (command, bool) {
	for _, c := range commands {
		if c.name == name {
			return c, true
		}
	}
	return command{}, false
}

// subcommands answers the commands whose name is the given prefix followed by a
// colon: font gives the font: family.
//
// A name that already carries a colon gets nothing back, because it named a
// command and missed. Answering `aru make:contoller` with the whole make family
// would bury the line that says the name is unknown under every name it is not.
func subcommands(prefix string) []command {
	if strings.Contains(prefix, ":") {
		return nil
	}
	var found []command
	for _, c := range commands {
		if strings.HasPrefix(c.name, prefix+":") {
			found = append(found, c)
		}
	}
	return found
}

// explain writes what one command says about itself.
//
// It is one function rather than a branch in each command, because a command
// that answered --help on its own would answer it in its own words, and the
// difference between two of them is invisible until somebody reads both.
func explain(c command, w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\n%s\n", c.usage, c.desc)
	if c.help != "" {
		fmt.Fprintf(w, "\n%s\n", c.help)
	}
}

// usage prints the command list. No emoji and no exclamation marks: the tone is
// sober everywhere, including here.
func usage(w io.Writer) {
	fmt.Fprint(w, "arandu — a Go framework for web applications, services and REST APIs\n\nusage: aru <command> [arguments]\n\n")

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	list(tw, commands)
	fmt.Fprint(tw, "\n  help\tthis list\n  version\tthe aru version\n")
	_ = tw.Flush()
}

// listFamily prints one family of commands the way usage prints the whole
// table.
func listFamily(w io.Writer, of []command) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	list(tw, of)
	_ = tw.Flush()
}

// list writes a name-and-description row per command.
//
// It takes the tabwriter rather than making one, because usage writes two more
// rows after these and all of them have to be measured together: a second
// writer would pad its own column and the two would not line up.
func list(tw *tabwriter.Writer, of []command) {
	for _, c := range of {
		fmt.Fprintf(tw, "  %s\t%s\n", c.name, c.desc)
	}
}

// commandCatalogue is the command table as the language server answers it to
// an editor, in the table's order: each command's name, usage line,
// description and the flags its usage line names.
func commandCatalogue() []lsp.Command {
	out := make([]lsp.Command, 0, len(commands))
	for _, c := range commands {
		out = append(out, lsp.CommandFromUsage(c.name, c.usage, c.desc))
	}
	return out
}

// lspCommands is how runLSP reaches the table. It is assigned in init because
// runLSP is an entry of the table, and a function the table's initializer
// refers to cannot refer to the table in turn.
var lspCommands func() []lsp.Command

func init() { lspCommands = commandCatalogue }

package main

import (
	"fmt"
	"os"
	"strings"
)

// Offline mode: one switch, and the refusal every touchpoint uses.
//
// Three things this program does reach the network. It asks the go command to
// place the component library the stylesheet is compiled against, it downloads
// the stylesheet compiler, and it downloads a font. On a machine with no network
// each of them failed in its own words, at its own moment, and none of them said
// what to put where to continue: one named a proxy nobody configured, one named
// a GitHub URL, one named a Google URL.
//
// So the switch is declared once and read everywhere, and the refusal has one
// shape: what would have been fetched, and the local path that satisfies it.
//
// It refuses to fetch, not to build. A machine that already has the module in
// its cache, the binary in ~/.arandu/bin and the font in assets/ builds exactly
// as it does online -- which is what makes the switch something a person can
// leave on.

const (
	// offlineFlag turns the switch on for one command, after the command name:
	// `aru view:build --offline`.
	//
	// It is accepted by the two commands whose fetches the switch gates, and by
	// no others: a flag that is taken and then ignored is worse than a flag that
	// is refused. Everything else reads the environment.
	offlineFlag = "--offline"

	// offlineEnv turns the switch on for a whole shell, and is what the flag
	// writes into.
	//
	// The touchpoints are reached from four commands -- view:build, dev, build
	// and new all compile views -- and the call path in between has no parameter
	// to carry a flag. Threading one through would put the switch in four places;
	// the environment is the one channel every layer already shares, so there is
	// a single place the answer comes from.
	offlineEnv = "ARANDU_OFFLINE"
)

// offlineUsage is what the flag says for itself.
const offlineUsage = "refuse to fetch anything from the network, and say where a local copy belongs"

// offline reports whether this run refuses to reach the network.
//
// Absent, empty, "0" and "false" are off. Everything else is on, because the
// value people write is "1", "true" or "yes" and a switch that only recognised
// one of them would be a switch that silently did nothing.
func offline() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(offlineEnv))) {
	case "", "0", "false":
		return false
	}
	return true
}

// setOffline turns the switch on for the rest of this process, and for the
// commands it shells out to.
func setOffline() {
	_ = os.Setenv(offlineEnv, "1")
}

// networkCall is one place in this program that can reach the network.
type networkCall struct {
	// File is where it is written, relative to the module root.
	File string
	// Call is the method that opens the socket, as the inventory recognises it:
	// the net/http call by name, or Command with the program it runs.
	Call string
	// Times is how many of them that file holds.
	Times int
	// Gate is what stops it when the switch is on, or why nothing does.
	Gate string
}

// networkCalls is the declared set: everything in this program that reaches out.
//
// It exists so the switch cannot quietly fall behind the code. The three
// touchpoints were found by reading the tree once; the fourth will be written by
// somebody who has never read this file, and the inventory test reads the tree
// again on every run and refuses a call that is not here.
//
// Not everything here is gated, and the entries say which are not and why.
// Running the go command to build or to serve is a compile, and refusing it
// offline would refuse the build a warm cache can do; `aru new` clones the
// skeleton, which has nothing local to fall back on; `aru trace` reads the
// application on this machine, which is reachable with no network at all. One is
// a gap rather than a decision, and is written as one: `font:search` and
// `font:info` download the catalogue and nothing stops them.
var networkCalls = []networkCall{
	// The three the switch owns.
	{
		File: "viewbuild.go", Call: `Command("go")`, Times: 1,
		Gate: "goOutput runs the go command with GOPROXY=off, and componentLibraryDir refuses the download before it",
	},
	{
		File: "internal/toolchain/toolchain.go", Call: "Get", Times: 1,
		Gate: "stylesheetCompiler refuses when the binary is not already in ~/.arandu/bin",
	},
	{
		File: "internal/fonts/fonts.go", Call: "NewRequest", Times: 1,
		Gate: "fontAdd refuses a catalogue install, and --file needs no network; fontSearch and fontInfo reach the same code and are not gated",
	},
	{
		File: "internal/fonts/fonts.go", Call: "Do", Times: 1,
		Gate: "fontAdd refuses a catalogue install, and --file needs no network; fontSearch and fontInfo reach the same code and are not gated",
	},

	// Reached over the loopback, so a machine with no network still has it.
	{File: "trace.go", Call: "NewRequest", Times: 1, Gate: "none: it reads the application running on this machine"},
	{File: "trace.go", Call: "Do", Times: 1, Gate: "none: it reads the application running on this machine"},

	// Compiles. A switch that refused them would refuse the build a warm cache
	// can do; what they still fetch is whatever the module cache lacks, and the
	// go command says so in its own words.
	{File: "build.go", Call: `Command("go")`, Times: 1, Gate: "none: compiling the project; it fetches whatever the module cache lacks"},
	{File: "delegate.go", Call: `Command("go")`, Times: 1, Gate: "none: running the project's own binary; it fetches whatever the module cache lacks"},
	{File: "dev.go", Call: `Command("go")`, Times: 1, Gate: "none: running the project's own binary; it fetches whatever the module cache lacks"},

	// The rest, each with the reason it is on its own.
	{File: "build.go", Call: `Command("git")`, Times: 1, Gate: "none: it reads the version out of the local repository"},
	{File: "build.go", Call: `Command("docker")`, Times: 1, Gate: "none: the image build is asked for by --docker, and the daemon reports its own failures"},
	{File: "new.go", Call: `Command("git")`, Times: 1, Gate: "none: cloning the skeleton is the whole command, and there is no local copy to fall back on"},
}

// offlineRefusal is the one message every touchpoint refuses with.
//
// artifact is what would have been fetched, named the way the person would
// search for it; local is where a copy of it belongs on this machine, as an
// absolute path, so the answer to "what do I do now" is a directory rather than
// a suggestion.
func offlineRefusal(artifact, local string) error {
	return fmt.Errorf(`%s is not on this machine, and offline mode refuses to fetch it.

  a local copy belongs at:
    %s

  or run again without %s and with %s unset`, artifact, local, offlineFlag, offlineEnv)
}

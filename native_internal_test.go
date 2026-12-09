package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// nativeProject writes the three files that make a directory an Arandu
// project, optionally gives it a native target, and moves into it.
func nativeProject(t *testing.T, withNativeTarget bool) string {
	t.Helper()

	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.com/app\n\ngo 1.26\n")
	writeFile(t, filepath.Join(root, "main.go"), "package main\n\nfunc main() {}\n")
	writeFile(t, filepath.Join(root, "arandu.toml"), "name = \"app\"\n")

	if withNativeTarget {
		writeFile(t, filepath.Join(root, nativeDir, "main.go"), "package main\n\nfunc main() {}\n")
	}

	chdir(t, root)

	// The temporary directory is behind a symlink on some systems, and the
	// project root is resolved rather than assembled -- so comparing what this
	// wrote against what the command answers needs the resolved form.
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

// TestAProjectWithNoNativeTargetIsToldHowToGetOne fixes which of two failures
// a person gets.
//
// Without the check, the compiler answers that a package does not exist, and
// that reads as a broken checkout. The actual state is a project that has not
// published a native target yet, and the fix is one command.
func TestAProjectWithNoNativeTargetIsToldHowToGetOne(t *testing.T) {
	nativeProject(t, false)

	_, err := nativeRoot()
	if err == nil {
		t.Fatal("a project with no native target was accepted")
	}
	for _, expected := range []string{nativeDir, "vendor:publish"} {
		if !strings.Contains(err.Error(), expected) {
			t.Errorf("the refusal does not mention %q: %v", expected, err)
		}
	}
}

// TestAProjectWithANativeTargetIsAccepted keeps the check above from refusing
// the case it exists for.
func TestAProjectWithANativeTargetIsAccepted(t *testing.T) {
	root := nativeProject(t, true)

	got, err := nativeRoot()
	if err != nil {
		t.Fatalf("a project with a native target was refused: %v", err)
	}
	if got != root {
		t.Errorf("the root is %q, want %q", got, root)
	}
}

// TestNotBeingInAProjectIsSaidBeforeAnythingAboutPlatforms fixes the order of
// two refusals that are true at the same time.
//
// Somebody who runs this in the wrong directory and asks for a platform that
// needs a toolchain is wrong about the directory. Answering about the Android
// SDK sends them to install one.
func TestNotBeingInAProjectIsSaidBeforeAnythingAboutPlatforms(t *testing.T) {
	nativeProject(t, false)

	var out, errs bytes.Buffer
	err := nativeBuild([]string{"-target", "android/arm64"}, &out, &errs)
	if err == nil {
		t.Fatal("a project with no native target built something")
	}
	if strings.Contains(err.Error(), "Android") {
		t.Errorf("the refusal is about the platform, not the project: %v", err)
	}
	if !strings.Contains(err.Error(), nativeDir) {
		t.Errorf("the refusal does not name what is missing: %v", err)
	}
}

// TestAPlatformThatNeedsAToolchainSaysSoInTheListing keeps somebody from
// discovering the cost by starting a build.
//
// The build itself is attempted now rather than refused: the packager drives
// the platform toolchains, and when one is missing its own message names what
// is missing better than a guess here would. What this fixes is that the price
// is readable before anybody types the command.
//
// The words are written out here rather than read from the table the listing
// is built from. Comparing a message against its own source passes whatever
// the table says, including "x" -- which is the shape this test had first, and
// it survived a mutation that emptied every explanation in the product.
func TestAPlatformThatNeedsAToolchainSaysSoInTheListing(t *testing.T) {
	var out bytes.Buffer
	if err := listNativeTargets(&out); err != nil {
		t.Fatal(err)
	}
	listing := out.String()

	for platform, expected := range map[string][]string{
		"android/arm64": {"Android SDK", "NDK", "JDK"},
		"ios/arm64":     {"Xcode", "provisioning"},
	} {
		target, known := nativeTargets[platform]
		if !known {
			t.Fatalf("%s is not a platform", platform)
		}
		for _, word := range expected {
			if !strings.Contains(target.needs, word) {
				t.Errorf("%s does not say it needs %q", platform, word)
			}
		}
		if !strings.Contains(listing, platform) {
			t.Errorf("%s is not in the listing", platform)
		}
	}
}

// TestThePackagedPlatformsAreTheOnesThatProduceAnArtifact keeps a target from
// claiming a package it cannot write.
func TestThePackagedPlatformsAreTheOnesThatProduceAnArtifact(t *testing.T) {
	for name, target := range nativeTargets {
		if target.installable && target.packages == "" {
			t.Errorf("%s has no bare binary anybody can install and names no packager", name)
		}
	}
}

// TestAnUnknownPlatformIsRefusedWithWhereToLook keeps a typo from reaching the
// compiler as a build for a platform nobody supports.
func TestAnUnknownPlatformIsRefusedWithWhereToLook(t *testing.T) {
	nativeProject(t, true)

	var out, errs bytes.Buffer
	err := nativeBuild([]string{"-target", "solaris/sparc"}, &out, &errs)
	if err == nil {
		t.Fatal("an unsupported platform was accepted")
	}
	if !strings.Contains(err.Error(), "-list") {
		t.Errorf("the refusal does not say where the platforms are listed: %v", err)
	}
}

// TestAnIOSLibraryForAnotherPlatformIsRefused keeps -ios-lib from being
// accepted by a build that would never link it: the binary would build and
// fail at the first call into the library, far from the flag that was wrong.
func TestAnIOSLibraryForAnotherPlatformIsRefused(t *testing.T) {
	nativeProject(t, true)

	var out, errs bytes.Buffer
	err := nativeBuild([]string{"-target", "android/arm64", "-ios-lib", "x.xcframework"}, &out, &errs)
	if err == nil {
		t.Fatal("an iOS library was accepted for Android")
	}
	if !strings.Contains(err.Error(), "-ios-lib") {
		t.Errorf("the refusal does not name the flag: %v", err)
	}
}

// TestTheAndroidOptionsAreRefusedElsewhere keeps -target-sdk, -bundle and -arch
// from being accepted by a build that would ignore them.
func TestTheAndroidOptionsAreRefusedElsewhere(t *testing.T) {
	nativeProject(t, true)

	for _, args := range [][]string{
		{"-target", "ios/arm64", "-target-sdk", "36"},
		{"-target", "ios/arm64", "-bundle"},
		{"-target", "darwin/arm64", "-arch", "arm64"},
	} {
		var out, errs bytes.Buffer
		err := nativeBuild(args, &out, &errs)
		if err == nil || !strings.Contains(err.Error(), args[2]) || !strings.Contains(err.Error(), "Android") {
			t.Errorf("%v was not refused by name: %v", args, err)
		}
	}
}

// TestAnAndroidArchitectureIsOneThePackagerBuilds refuses a name the packager
// has no compiler for, which would leave a package with no library in it.
func TestAnAndroidArchitectureIsOneThePackagerBuilds(t *testing.T) {
	archs, err := androidArchs("arm64, arm,arm64")
	if err != nil || strings.Join(archs, ",") != "arm64,arm" {
		t.Errorf("androidArchs = %v, %v; want arm64,arm", archs, err)
	}
	if archs, err := androidArchs(""); err != nil || archs != nil {
		t.Errorf("no -arch answered %v, %v; want the target's own", archs, err)
	}
	if _, err := androidArchs("arm64-v8a"); err == nil || !strings.Contains(err.Error(), "arm64-v8a") {
		t.Errorf("an ABI name was accepted as an architecture: %v", err)
	}
}

// TestABundleIsWrittenAsOne keeps -bundle and -output from disagreeing: a
// bundle written to a name ending in .apk is a file nothing installs.
func TestABundleIsWrittenAsOne(t *testing.T) {
	nativeProject(t, true)

	var out, errs bytes.Buffer
	err := nativeBuild([]string{"-target", "android/arm64", "-bundle", "-output", "bin/app.apk"}, &out, &errs)
	if err == nil || !strings.Contains(err.Error(), ".aab") {
		t.Errorf("a bundle was accepted under an .apk name: %v", err)
	}
	if err := nativeBuild([]string{"-target", "android/arm64", "-target-sdk", "-1"}, &out, &errs); err == nil {
		t.Error("a negative API level was accepted")
	}
}

// TestEveryPlatformIsListedWithItsPrice keeps the list from being a list of
// only the easy ones.
//
// A platform that is absent reads as one nobody thought about. A platform with
// its cost written next to it is a decision somebody can make.
func TestEveryPlatformIsListedWithItsPrice(t *testing.T) {
	var out bytes.Buffer
	if err := listNativeTargets(&out); err != nil {
		t.Fatal(err)
	}
	listing := out.String()

	for name, target := range nativeTargets {
		if !strings.Contains(listing, name) {
			t.Errorf("%s is not listed", name)
		}
		if target.note == "" {
			t.Errorf("%s is listed with nothing said about it", name)
		}
	}

	if !strings.Contains(listing, "needs a toolchain") {
		t.Error("the listing does not explain its own mark")
	}
}

// TestTheLongestPlatformDoesNotRunIntoItsDescription keeps the target table
// readable when a newly named platform is longer than the original column.
func TestTheLongestPlatformDoesNotRunIntoItsDescription(t *testing.T) {
	var out bytes.Buffer
	if err := listNativeTargets(&out); err != nil {
		t.Fatal(err)
	}

	const line = "iossimulator/arm64 Apple silicon simulator"
	if !strings.Contains(out.String(), line) {
		t.Fatalf("the longest platform is not separated from its description:\n%s", out.String())
	}
}

// TestAppleSiliconSimulatorIsNotADeviceTarget fixes the ambiguity that appeared
// when both sides of Apple's boundary started using arm64.
//
// GOOS and GOARCH alone no longer say which SDK to use. Reusing ios/arm64 for
// the simulator signs an IPA for a phone; reusing ios/amd64 produces a binary
// an Apple silicon simulator cannot run without translation.
func TestAppleSiliconSimulatorIsNotADeviceTarget(t *testing.T) {
	simulator, known := nativeTargets["iossimulator/arm64"]
	if !known {
		t.Fatal("the Apple silicon simulator has no explicit target")
	}
	if simulator.packages != "ios" || simulator.packageArch != "simarm64" {
		t.Errorf("the simulator reaches the packager as %q/%q", simulator.packages, simulator.packageArch)
	}
	if simulator.packageSuffix != ".app" {
		t.Errorf("the simulator writes %q instead of an app bundle", simulator.packageSuffix)
	}
	if !strings.Contains(simulator.note, "simulator") {
		t.Errorf("the target does not identify itself as a simulator: %q", simulator.note)
	}
	if device := nativeTargets["ios/arm64"]; device.packageArch == simulator.packageArch {
		t.Error("the device and simulator collapse to the same packager architecture")
	}
}

// TestIntelSimulatorWritesAnAppByDefault keeps the destination name from
// silently selecting device packaging. The iOS packager distinguishes a
// simulator .app from a device .ipa by the suffix of the requested output.
func TestIntelSimulatorWritesAnAppByDefault(t *testing.T) {
	simulator, known := nativeTargets["ios/amd64"]
	if !known {
		t.Fatal("the Intel simulator has no target")
	}
	if simulator.packageSuffix != ".app" {
		t.Errorf("the Intel simulator writes %q instead of an app bundle", simulator.packageSuffix)
	}
}

// TestNativeBuildHelpNamesEveryAcceptedOption keeps packaging and signing
// options from existing only in the parser. The common dispatcher answers
// --help before nativeBuild runs, so this exercises the public path.
func TestNativeBuildHelpNamesEveryAcceptedOption(t *testing.T) {
	t.Chdir(t.TempDir())

	code, stdout, stderr := exercise(t, "native:build", "--help")
	if code != 0 {
		t.Fatalf("aru native:build --help exited %d: %s", code, stderr)
	}

	for _, name := range []string{
		"target",
		"output",
		"list",
		"package",
		"appid",
		"name",
		"version",
		"icon",
		"signkey",
		"signpass",
		"ios-lib",
		"target-sdk",
		"bundle",
		"arch",
		"x",
	} {
		if !strings.Contains(stdout, "-"+name) {
			t.Errorf("aru native:build --help does not name -%s: %q", name, stdout)
		}
	}
}

// TestTheBrowserIsTheOnlyTargetBuiltWithoutCgo fixes the one thing that decides
// whether a platform can draw at all.
//
// The window, the input and the GPU are reached through the operating system's
// own libraries; there is no pure-Go path to any of them. A target built
// without cgo compiles and opens nothing. The browser is the exception because
// there the browser is the window.
func TestTheBrowserIsTheOnlyTargetBuiltWithoutCgo(t *testing.T) {
	for name := range nativeTargets {
		goos, _, _ := strings.Cut(name, "/")
		wantCgo := goos != "js"

		if got := cgoFor(goos); got != wantCgo {
			t.Errorf("%s builds with cgo=%v, want %v", name, got, wantCgo)
		}
	}
}

// TestEveryWindowsArtifactIsNamedLikeOne keeps a build for Windows from
// producing a file that machine will not run.
func TestEveryWindowsArtifactIsNamedLikeOne(t *testing.T) {
	for name, target := range nativeTargets {
		goos, _, _ := strings.Cut(name, "/")

		switch goos {
		case "windows":
			if target.extension != ".exe" {
				t.Errorf("%s produces %q, and Windows will not run it", name, target.extension)
			}
		case "js":
			if target.extension != ".wasm" {
				t.Errorf("%s produces %q, and a browser will not load it", name, target.extension)
			}
		default:
			if target.extension != "" {
				t.Errorf("%s produces %q, and nothing on that platform expects a suffix", name, target.extension)
			}
		}
	}
}

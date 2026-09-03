// Package toolchain downloads and caches the one binary the view layer needs.
//
// The promise is `git clone && aru dev`: no Node, no node_modules, no package
// manager. Having a build step is allowed; being Node is not. So the Tailwind
// standalone CLI is fetched as a single binary, pinned to a version, and cached
// in ~/.arandu/bin -- the same shape the Go toolchain uses for itself.
//
// One binary, not two: the view compiler is kyse, which is part of `aru` rather
// than something to download.
//
// Nothing here reaches npm, and nothing here is optional at runtime: the built
// artifacts are committed to the project, so a deploy still needs only `go build`.
package toolchain

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// DefaultTailwindVersion is pinned rather than tracked. A build that silently
// picks up a new major of Tailwind is a build that breaks on someone else's
// machine and not on yours, which is the worst kind. Override in arandu.toml.
const DefaultTailwindVersion = "v4.3.3"

// Tool is one managed binary.
type Tool struct {
	// Name is what the binary is called on disk and in messages.
	Name string
	// Repo is the GitHub repository that publishes the release.
	Repo string
	// Version is the release tag, and it is part of the cached path: two
	// projects pinning different versions do not fight over one file.
	Version string
	// asset names the release artifact for a platform, and reports whether the
	// platform is published at all.
	asset func(goos, goarch, libc string) (string, bool)
	// checksums is the release artifact listing "<sha256>  <name>" lines.
	checksums string
	// base is where the release is served from, and it is empty everywhere
	// except in the tests: a download and an integrity check that can only be
	// exercised against the real GitHub are a download and an integrity check
	// nothing proves.
	base string
}

// releaseBase is the directory the release artifacts are published under.
func (t Tool) releaseBase() string {
	if t.base != "" {
		return t.base
	}
	return fmt.Sprintf("https://github.com/%s/releases/download/%s/", t.Repo, t.Version)
}

// Tailwind returns the standalone Tailwind CLI.
//
// Standalone is the whole point: Tailwind publishes this binary precisely for
// people who do not want Node in the project, and it is the only form of
// Tailwind this project will ever use. Never `npx tailwindcss`, never the npm
// package.
func Tailwind(version string) Tool {
	if version == "" {
		version = DefaultTailwindVersion
	}
	return Tool{
		Name:      "tailwindcss",
		Repo:      "tailwindlabs/tailwindcss",
		Version:   version,
		checksums: "sha256sums.txt",
		asset: func(goos, goarch, libc string) (string, bool) {
			switch goos {
			case "darwin":
				switch goarch {
				case "arm64":
					return "tailwindcss-macos-arm64", true
				case "amd64":
					return "tailwindcss-macos-x64", true
				}
			case "linux":
				// Two Linux builds, and picking the wrong one fails in a way
				// that says the opposite of what is wrong:
				//
				//	fork/exec …/tailwindcss-v4.3.3: no such file or directory
				//
				// naming the file that was just downloaded and is right there.
				// What is missing is the dynamic loader -- the glibc build on a
				// musl system, which is every Alpine image, and Alpine is what
				// the Dockerfile builds in.
				//
				// The alternative was gcompat in every Dockerfile. Downloading
				// the right binary is one place instead of one per project.
				suffix := ""
				if libc == "musl" {
					suffix = "-musl"
				}
				switch goarch {
				case "arm64":
					return "tailwindcss-linux-arm64" + suffix, true
				case "amd64":
					return "tailwindcss-linux-x64" + suffix, true
				}
			case "windows":
				if goarch == "amd64" {
					return "tailwindcss-windows-x64.exe", true
				}
			}
			return "", false
		},
	}
}

// libc is which C library this system has: "musl" or "gnu".
//
// It is decided by looking for musl's dynamic loader rather than by reading
// /etc/os-release, because the question is what can load a binary and not which
// distribution somebody is on -- a glibc binary on Alpine fails the same way
// whatever the release file says.
//
// Anything that is not Linux is "gnu", which is a lie and does not matter: the
// macOS and Windows assets have no variants to choose between.
func libc() string {
	if runtime.GOOS != "linux" {
		return "gnu"
	}
	for _, loader := range []string{
		"/lib/ld-musl-x86_64.so.1",
		"/lib/ld-musl-aarch64.so.1",
	} {
		if _, err := os.Stat(loader); err == nil {
			return "musl"
		}
	}
	return "gnu"
}

// Dir is where the managed binaries live: ~/.arandu/bin.
//
// Outside the project, because a binary per project would mean a download per
// project; and outside GOPATH, because these are not Go modules.
func Dir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("finding the home directory: %w", err)
	}
	return filepath.Join(home, ".arandu", "bin"), nil
}

// Path is where this exact version of the tool is cached.
func (t Tool) Path() (string, error) {
	dir, err := Dir()
	if err != nil {
		return "", err
	}
	name := t.Name + "-" + t.Version
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name), nil
}

// Ensure returns the path to the binary, downloading it on first use.
//
// It reports progress to w, because a silent thirty-second pause on the first
// run reads as a hang.
func (t Tool) Ensure(w io.Writer) (string, error) {
	path, err := t.Path()
	if err != nil {
		return "", err
	}

	assetName, ok := t.asset(runtime.GOOS, runtime.GOARCH, libc())
	if !ok {
		// Nothing is published for this platform, so there is nothing to check a
		// binary against either: here the answer is one somebody put in place
		// themselves, which is what the message says to do.
		if _, statErr := os.Stat(path); statErr == nil {
			return path, nil
		}
		return "", fmt.Errorf("%s does not publish a binary for %s/%s: install it yourself and put it in %s",
			t.Name, runtime.GOOS, runtime.GOARCH, filepath.Dir(path))
	}

	if _, statErr := os.Stat(path); statErr == nil {
		if err := t.verifyCached(path, assetName); err != nil {
			return "", err
		}
		return path, nil
	}

	fmt.Fprintf(w, "downloading %s %s\n", t.Name, t.Version)

	base := t.releaseBase()
	body, err := fetch(base + assetName)
	if err != nil {
		return "", err
	}

	// The checksum comes from the same release, so it proves the bytes arrived
	// intact -- not that the release itself is trustworthy. That is what pinning
	// the version is for: an existing cached binary is never replaced silently.
	sums, err := fetch(base + t.checksums)
	if err != nil {
		return "", err
	}
	want, err := checksumFor(string(sums), assetName)
	if err != nil {
		return "", err
	}
	got := sha256.Sum256(body)
	if hex.EncodeToString(got[:]) != want {
		return "", fmt.Errorf("%s: the downloaded %s does not match the published checksum", t.Name, assetName)
	}

	// The asset is the binary itself. Tailwind publishes it that way, and it is
	// the only tool this package fetches, so there is no archive to extract.
	binary := body

	// The record goes first. Both files are published by a rename, so each one
	// appears whole; publishing them in this order is what makes the pair whole
	// as well -- another process arriving between the two finds either nothing
	// or a binary its record already vouches for, and never a binary alone.
	if err := recordDigest(path, want); err != nil {
		return "", err
	}
	if err := install(path, binary); err != nil {
		return "", err
	}
	return path, nil
}

// digestSuffix names the file holding what the binary beside it hashed to when
// it was verified.
const digestSuffix = ".sha256"

// verifyCached refuses a cached binary that is not the one that was verified
// when it arrived.
//
// The download proves the bytes against the published checksum and then hands
// the path to whoever runs the tool, so without this the proof lasts exactly
// until the file is written: what is executed on every later `aru dev` is
// whatever is at that path by then, and putting something else there is an
// ordinary write to a file in the home directory.
//
// The digest is recorded beside the binary, which is what keeps the check local
// -- a verified cache costs one hash and no request. A binary with no record is
// held to the published checksums instead, and a machine that cannot reach them
// has nothing to tell the genuine one from the other, so it refuses rather than
// runs it.
func (t Tool) verifyCached(path, assetName string) error {
	got, err := fileDigest(path)
	if err != nil {
		return err
	}

	recorded, err := os.ReadFile(path + digestSuffix)
	if err == nil {
		if strings.TrimSpace(string(recorded)) != got {
			return t.alteredError(path)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	// No record: a binary cached before there was one, or one somebody put here.
	sums, err := fetch(t.releaseBase() + t.checksums)
	if err != nil {
		return fmt.Errorf("%s: %s has no recorded checksum and the published ones are out of reach: %w\nDelete it to download it again", t.Name, path, err)
	}
	want, err := checksumFor(string(sums), assetName)
	if err != nil {
		return err
	}
	if want != got {
		return t.alteredError(path)
	}
	return recordDigest(path, got)
}

func (t Tool) alteredError(path string) error {
	return fmt.Errorf("%s: the cached binary at %s is not the one that was verified.\nDelete it and it will be downloaded again", t.Name, path)
}

// fileDigest is the sha256 of a file, read in pieces: the cached binary is tens
// of megabytes and nothing here needs it in memory.
func fileDigest(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()

	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// recordDigest writes down what the binary hashed to, so the next run can hold
// it to that without asking the network what it should be.
func recordDigest(path, digest string) error {
	return publish(path+digestSuffix, []byte(digest+"\n"), 0o644)
}

// install writes the binary at path, executable, and either completely or not at
// all.
func install(path string, binary []byte) error {
	return publish(path, binary, 0o755)
}

// publish writes one file of the cache, completely or not at all.
//
// It is the only way anything is written there, because everything there is
// read by other processes the instant it appears: the write goes to a temporary
// in the same directory and is renamed into place, so two `aru dev` running at
// once never observe a half-written binary or a half-written record of one.
//
// The temporary is named for this call rather than a fixed "<path>.partial": a
// fixed one is the same file for both of them, so they interleave their bytes
// into it and one renames what the other is still writing, which is the outcome
// the rename exists to prevent.
//
// Nothing is left behind on the way out. A temporary named for one call is a
// file nothing will ever look at again -- the next run writes its own -- so a
// failed rename used to leave it in the cache directory for good.
func publish(path string, content []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".partial-*")
	if err != nil {
		return err
	}
	// After a successful rename there is nothing left to remove, and saying so
	// is not a failure worth reporting.
	defer func() { _ = os.Remove(tmp.Name()) }()

	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// CreateTemp opens at 0o600, and the mode is set before the rename rather
	// than after so nothing at the published path is ever briefly unreadable or,
	// for the binary, unrunnable.
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Sweep deletes cached binaries for tools that no longer exist, naming each one
// it removed on w.
//
// Nothing else ever deletes them. The cached file name carries the version
// ([Tool.Path]), so a new pin writes a new file instead of replacing the old
// one, and a tool that stops being asked for is never asked for again -- templ's
// binary is 13 MB and was last useful before kyse existed.
//
// It touches only what this package recognises as retired. A tool still in use
// is left alone, and so is any other file: the message for an unpublished
// platform tells people to put their own binary in this directory, and a sweep
// that deleted it would be answering one problem by causing another.
func Sweep(w io.Writer) error {
	dir, err := Dir()
	if err != nil {
		return err
	}
	return sweep(dir, w)
}

func sweep(dir string, w io.Writer) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		// Nothing has been downloaded on this machine yet.
		return nil
	}
	if err != nil {
		return fmt.Errorf("reading %s: %w", dir, err)
	}
	for _, e := range entries {
		if e.IsDir() || !isRetiredBinary(e.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return fmt.Errorf("removing the cached binary for a retired tool: %w", err)
		}
		fmt.Fprintf(w, "removed %s from %s: it is no longer a tool aru uses\n", e.Name(), dir)
	}
	return nil
}

func fetch(url string) ([]byte, error) {
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("downloading %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("downloading %s: %s", url, resp.Status)
	}
	// A release asset that turns out to be hundreds of megabytes is a redirect
	// gone wrong, not a toolchain.
	return io.ReadAll(io.LimitReader(resp.Body, 200<<20))
}

// checksumFor finds the line for one asset in a checksums file.
//
// The format is "<sha256>  <filename>", and the filename comes in three spellings
// in the wild: bare, "./name" as Tailwind publishes it, and "*name" as the
// sha256sum binary format writes it. All three name the same asset, and a parser
// that handles one of them fails on first use, on somebody else's machine.
func checksumFor(sums, asset string) (string, error) {
	for _, line := range strings.Split(sums, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		name := strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./")
		if name == asset {
			return fields[0], nil
		}
	}
	return "", fmt.Errorf("the checksums file has no entry for %s", asset)
}

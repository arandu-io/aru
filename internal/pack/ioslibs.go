package pack

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// Libraries an iOS application is built with that are not Go.
//
// A library is named by the project with -ios-lib and is one of three things:
// an .xcframework, which carries one build per platform and is the form Apple
// and most vendors ship; a .framework; or a bare library, .a or .dylib. The
// packager downloads nothing. What a library is, and the terms it is used
// under, are the project's.
//
// For each architecture the executable is compiled for, the build of each
// library that matches it is put on the link line. A static library ends there:
// its code is inside the executable. A dynamic one is also copied into the
// application's Frameworks directory, which the executable searches at launch,
// and is signed with it.
//
// A static library contributes only the members something references. A
// library whose entry points nothing in the Go calls directly -- one a Go
// binding opens with dlopen and dlsym, which on iOS has to be the executable
// itself -- needs a reference to those symbols in the application's own cgo.
// That is the application's knowledge, not the packager's, and forcing every
// member in would put the whole library into every build that names it.

// iosLibrary is one library resolved for one architecture of one build.
type iosLibrary struct {
	// path is the framework directory or the library file to link.
	path string
	// framework says path is a .framework directory.
	framework bool
	// dynamic says the library is loaded at launch rather than linked in.
	dynamic bool
}

// name is what the linker calls the framework: its directory without the
// extension.
func (l iosLibrary) name() string {
	return strings.TrimSuffix(filepath.Base(l.path), ".framework")
}

// linkFlags is what the library adds to the linker's command line.
func (l iosLibrary) linkFlags() []string {
	if l.framework {
		return []string{"-F" + filepath.Dir(l.path), "-framework", l.name()}
	}
	return []string{l.path}
}

// iosLinkFlags is every library's flags, and the search path for the ones
// that are loaded at launch.
func iosLinkFlags(libs []iosLibrary) []string {
	var flags []string
	dynamic := false
	for _, l := range libs {
		flags = append(flags, l.linkFlags()...)
		dynamic = dynamic || l.dynamic
	}
	if dynamic {
		flags = append(flags, "-Wl,-rpath,@executable_path/Frameworks")
	}
	return flags
}

// xcframeworkSlice is one entry of an xcframework's AvailableLibraries.
type xcframeworkSlice struct {
	Identifier    string   `json:"LibraryIdentifier"`
	Path          string   `json:"LibraryPath"`
	BinaryPath    string   `json:"BinaryPath"`
	Architectures []string `json:"SupportedArchitectures"`
	Platform      string   `json:"SupportedPlatform"`
	Variant       string   `json:"SupportedPlatformVariant"`
}

// parseXCFramework reads the AvailableLibraries of an xcframework's
// Info.plist, given as JSON.
func parseXCFramework(data []byte) ([]xcframeworkSlice, error) {
	var info struct {
		Libraries []xcframeworkSlice `json:"AvailableLibraries"`
	}
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, err
	}
	return info.Libraries, nil
}

// pickSlice answers the slice built for the platform (ios, tvos), the variant
// (empty for a device, "simulator") and the architecture, as Apple names it.
func pickSlice(available []xcframeworkSlice, platform, variant, arch string) (xcframeworkSlice, error) {
	var seen []string
	for _, s := range available {
		seen = append(seen, s.Identifier)
		if s.Platform == platform && s.Variant == variant && slices.Contains(s.Architectures, arch) {
			return s, nil
		}
	}
	want := platform + "-" + arch
	if variant != "" {
		want += "-" + variant
	}
	return xcframeworkSlice{}, fmt.Errorf("it has no build for %s; it has %s", want, strings.Join(seen, ", "))
}

// resolveIOSLibrary finds the build of one named library for one platform,
// variant and architecture.
//
// The path is made absolute: the linker runs in a directory of the go
// command's own, where a relative path names nothing.
func resolveIOSLibrary(path, platform, variant, arch string) (iosLibrary, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return iosLibrary{}, fmt.Errorf("ios library: %w", err)
	}
	if _, err := os.Stat(path); err != nil {
		return iosLibrary{}, fmt.Errorf("ios library: %w", err)
	}
	var binaryPath string
	switch filepath.Ext(path) {
	case ".xcframework":
		plist, err := runCmdRaw(exec.Command("plutil", "-convert", "json", "-o", "-", filepath.Join(path, "Info.plist")))
		if err != nil {
			return iosLibrary{}, fmt.Errorf("ios library %s: %w", path, err)
		}
		available, err := parseXCFramework(plist)
		if err != nil {
			return iosLibrary{}, fmt.Errorf("ios library %s: Info.plist: %w", path, err)
		}
		slice, err := pickSlice(available, platform, variant, arch)
		if err != nil {
			return iosLibrary{}, fmt.Errorf("ios library %s: %w", path, err)
		}
		lib := filepath.Join(path, slice.Identifier, slice.Path)
		if filepath.Ext(lib) != ".framework" {
			return classify(iosLibrary{path: lib}, lib)
		}
		// BinaryPath is relative to the slice's directory and names the
		// framework's binary, which a macOS-style framework keeps under
		// Versions/A. Older xcframeworks leave it out.
		binaryPath = filepath.Join(lib, strings.TrimSuffix(slice.Path, ".framework"))
		if slice.BinaryPath != "" {
			binaryPath = filepath.Join(path, slice.Identifier, slice.BinaryPath)
		}
		return classify(iosLibrary{path: lib, framework: true}, binaryPath)
	case ".framework":
		binaryPath = filepath.Join(path, strings.TrimSuffix(filepath.Base(path), ".framework"))
		return classify(iosLibrary{path: path, framework: true}, binaryPath)
	case ".a", ".dylib":
		return classify(iosLibrary{path: path}, path)
	default:
		return iosLibrary{}, fmt.Errorf("ios library %s: not an .xcframework, a .framework, an .a or a .dylib", path)
	}
}

// classify reads whether the library's binary is a static archive or is
// loaded at launch.
func classify(lib iosLibrary, binaryPath string) (iosLibrary, error) {
	f, err := os.Open(binaryPath)
	if err != nil {
		return iosLibrary{}, fmt.Errorf("ios library %s: %w", lib.path, err)
	}
	defer f.Close()
	static, err := isStaticArchive(f)
	if err != nil {
		return iosLibrary{}, fmt.Errorf("ios library %s: %w", binaryPath, err)
	}
	lib.dynamic = !static
	return lib, nil
}

// arMagic opens every static archive, and fatMagic a universal binary, whose
// slices may each be one.
var (
	arMagic  = []byte("!<arch>\n")
	fatMagic = uint32(0xcafebabe)
)

// isStaticArchive answers whether r is a static archive, alone or as the
// first slice of a universal binary. Anything else is taken for a Mach-O the
// loader opens.
func isStaticArchive(r io.ReaderAt) (bool, error) {
	head := make([]byte, 8)
	if _, err := r.ReadAt(head, 0); err != nil {
		return false, err
	}
	if bytes.Equal(head, arMagic) {
		return true, nil
	}
	if binary.BigEndian.Uint32(head[:4]) != fatMagic {
		return false, nil
	}
	// fat_header is magic and nfat_arch; each fat_arch is cputype,
	// cpusubtype, offset, size and align, all big-endian 32-bit.
	if binary.BigEndian.Uint32(head[4:8]) == 0 {
		return false, errors.New("a universal binary with no architecture in it")
	}
	entry := make([]byte, 20)
	if _, err := r.ReadAt(entry, 8); err != nil {
		return false, err
	}
	offset := int64(binary.BigEndian.Uint32(entry[8:12]))
	if _, err := r.ReadAt(head, offset); err != nil {
		return false, err
	}
	return bytes.Equal(head, arMagic), nil
}

// iosLibrariesFor resolves every library the project named for one
// architecture of one build.
func iosLibrariesFor(paths []string, target, arch string) ([]iosLibrary, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	config, err := iosCompilerConfiguration(target, arch, 0)
	if err != nil {
		return nil, err
	}
	variant := ""
	if iosSimulatorArch(arch) {
		variant = "simulator"
	}
	libs := make([]iosLibrary, 0, len(paths))
	for _, p := range paths {
		lib, err := resolveIOSLibrary(p, target, variant, config.toolchainArch)
		if err != nil {
			return nil, err
		}
		libs = append(libs, lib)
	}
	return libs, nil
}

// embedIOSLibraries copies the libraries loaded at launch into the
// application's Frameworks directory. The same library is named once per
// architecture; the first architecture's build is the one copied, which is
// what a build for one architecture -- every build this packager makes for a
// device or the simulator -- needs.
func embedIOSLibraries(app string, libs []iosLibrary) error {
	dir := filepath.Join(app, "Frameworks")
	for _, l := range libs {
		if !l.dynamic {
			continue
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		dst := filepath.Join(dir, filepath.Base(l.path))
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if _, err := runCmd(exec.Command("cp", "-R", l.path, dst)); err != nil {
			return err
		}
	}
	return nil
}

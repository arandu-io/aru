package pack

import (
	"bytes"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// onnxruntimeSlices is the AvailableLibraries of a vendor's static
// xcframework: a device build, a simulator build and a Mac Catalyst build,
// the last two for two architectures each.
const onnxruntimeSlices = `{"AvailableLibraries": [
	{"BinaryPath": "onnxruntime.framework/onnxruntime", "LibraryIdentifier": "ios-arm64_x86_64-simulator",
	 "LibraryPath": "onnxruntime.framework", "SupportedArchitectures": ["arm64", "x86_64"],
	 "SupportedPlatform": "ios", "SupportedPlatformVariant": "simulator"},
	{"BinaryPath": "onnxruntime.framework/Versions/A/onnxruntime", "LibraryIdentifier": "ios-arm64_x86_64-maccatalyst",
	 "LibraryPath": "onnxruntime.framework", "SupportedArchitectures": ["arm64", "x86_64"],
	 "SupportedPlatform": "ios", "SupportedPlatformVariant": "maccatalyst"},
	{"BinaryPath": "onnxruntime.framework/onnxruntime", "LibraryIdentifier": "ios-arm64",
	 "LibraryPath": "onnxruntime.framework", "SupportedArchitectures": ["arm64"],
	 "SupportedPlatform": "ios"}
], "CFBundlePackageType": "XFWK", "XCFrameworkFormatVersion": "1.0"}`

// TestTheBuildOfTheDeviceOrTheSimulatorIsPicked fixes which slice each build
// links. arm64 is in three of them, and only the platform variant tells the
// device's from the simulator's and the Mac's: linking the wrong one is an
// error from the linker at best, and a binary for the wrong platform at worst.
func TestTheBuildOfTheDeviceOrTheSimulatorIsPicked(t *testing.T) {
	available, err := parseXCFramework([]byte(onnxruntimeSlices))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ variant, arch, want string }{
		{"", "arm64", "ios-arm64"},
		{"simulator", "arm64", "ios-arm64_x86_64-simulator"},
		{"simulator", "x86_64", "ios-arm64_x86_64-simulator"},
	} {
		got, err := pickSlice(available, "ios", c.variant, c.arch)
		if err != nil {
			t.Errorf("%s %s: %v", c.variant, c.arch, err)
			continue
		}
		if got.Identifier != c.want {
			t.Errorf("%s %s picked %s, want %s", c.variant, c.arch, got.Identifier, c.want)
		}
	}
}

// TestAMissingBuildSaysWhichOnesThereAre keeps the refusal actionable: the
// person reading it learns what the library was built for.
func TestAMissingBuildSaysWhichOnesThereAre(t *testing.T) {
	available, err := parseXCFramework([]byte(onnxruntimeSlices))
	if err != nil {
		t.Fatal(err)
	}
	_, err = pickSlice(available, "tvos", "", "arm64")
	if err == nil {
		t.Fatal("a library with no tvOS build was resolved for tvOS")
	}
	for _, want := range []string{"tvos-arm64", "ios-arm64", "ios-arm64_x86_64-simulator"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %s: %v", want, err)
		}
	}
}

// machoDylib is the start of a 64-bit Mach-O dynamic library: the magic, the
// CPU type and subtype, and MH_DYLIB.
func machoDylib() []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b[0:], 0xfeedfacf)
	binary.LittleEndian.PutUint32(b[4:], 0x0100000c)
	binary.LittleEndian.PutUint32(b[12:], 6)
	return b
}

// universal wraps slices in a universal binary's header, the first slice at
// offset 4096.
func universal(slices ...[]byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, uint32(0xcafebabe))
	_ = binary.Write(&b, binary.BigEndian, uint32(len(slices)))
	offset := uint32(4096)
	for _, s := range slices {
		for _, v := range []uint32{0x0100000c, 0, offset, uint32(len(s)), 12} {
			_ = binary.Write(&b, binary.BigEndian, v)
		}
		offset += 4096
	}
	out := append(b.Bytes(), make([]byte, 4096-b.Len())...)
	for _, s := range slices {
		page := make([]byte, 4096)
		copy(page, s)
		out = append(out, page...)
	}
	return out
}

// TestAStaticLibraryIsToldFromADynamicOne fixes the one decision that changes
// what goes in the application: a static library is inside the executable, a
// dynamic one has to be copied beside it or the application does not start.
func TestAStaticLibraryIsToldFromADynamicOne(t *testing.T) {
	archive := append([]byte("!<arch>\n"), make([]byte, 64)...)
	for name, c := range map[string]struct {
		data   []byte
		static bool
	}{
		"archive":           {archive, true},
		"universal archive": {universal(archive, archive), true},
		"dylib":             {machoDylib(), false},
		"universal dylib":   {universal(machoDylib()), false},
	} {
		got, err := isStaticArchive(bytes.NewReader(c.data))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got != c.static {
			t.Errorf("%s read as static=%v, want %v", name, got, c.static)
		}
	}
}

// TestALibraryIsPutOnTheLinkLineAsWhatItIs fixes the flags: a framework by
// its directory and name, a bare library by its path, and the search path
// for the Frameworks directory only when something is loaded from there.
func TestALibraryIsPutOnTheLinkLineAsWhatItIs(t *testing.T) {
	static := iosLibrary{path: "/x/ios-arm64/onnxruntime.framework", framework: true}
	archive := iosLibrary{path: "/x/libfoo.a"}
	got := iosLinkFlags([]iosLibrary{static, archive})
	want := []string{"-F/x/ios-arm64", "-framework", "onnxruntime", "/x/libfoo.a"}
	if !slices.Equal(got, want) {
		t.Errorf("static flags are %q, want %q", got, want)
	}

	dynamic := iosLibrary{path: "/y/Bar.framework", framework: true, dynamic: true}
	got = iosLinkFlags([]iosLibrary{dynamic})
	if !slices.Contains(got, "-Wl,-rpath,@executable_path/Frameworks") {
		t.Errorf("a dynamic library is linked without the Frameworks search path: %q", got)
	}
}

// TestALibraryPathWithASpaceStaysOneArgument keeps a path such as
// "~/Mobile Documents/x.xcframework" from being split into two by the go
// command, which reads CGO_LDFLAGS as a space-separated list.
func TestALibraryPathWithASpaceStaysOneArgument(t *testing.T) {
	env := iosProgramEnv(nil, "arm64", "clang", "-arch arm64", "-F/a b/ios-arm64", "-framework", "onnxruntime")
	var ldflags string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "CGO_LDFLAGS="); ok {
			ldflags = v
		}
	}
	if !strings.Contains(ldflags, "'-F/a b/ios-arm64' -framework onnxruntime") {
		t.Errorf("CGO_LDFLAGS is %q", ldflags)
	}
	if !strings.HasPrefix(ldflags, "-lresolv -arch arm64") {
		t.Errorf("the platform's own flags are gone: %q", ldflags)
	}
}

// writeXCFramework writes an xcframework with a static device build and a
// dynamic simulator build of Foo.
func writeXCFramework(t *testing.T, dir string) string {
	t.Helper()
	root := filepath.Join(dir, "Foo.xcframework")
	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>AvailableLibraries</key><array>
<dict><key>BinaryPath</key><string>Foo.framework/Foo</string><key>LibraryIdentifier</key><string>ios-arm64</string>
<key>LibraryPath</key><string>Foo.framework</string><key>SupportedArchitectures</key><array><string>arm64</string></array>
<key>SupportedPlatform</key><string>ios</string></dict>
<dict><key>BinaryPath</key><string>Foo.framework/Foo</string><key>LibraryIdentifier</key><string>ios-arm64-simulator</string>
<key>LibraryPath</key><string>Foo.framework</string><key>SupportedArchitectures</key><array><string>arm64</string></array>
<key>SupportedPlatform</key><string>ios</string><key>SupportedPlatformVariant</key><string>simulator</string></dict>
</array>
<key>CFBundlePackageType</key><string>XFWK</string><key>XCFrameworkFormatVersion</key><string>1.0</string>
</dict></plist>`
	files := map[string][]byte{
		"Info.plist":                            []byte(plist),
		"ios-arm64/Foo.framework/Foo":           append([]byte("!<arch>\n"), make([]byte, 64)...),
		"ios-arm64-simulator/Foo.framework/Foo": machoDylib(),
	}
	for name, data := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestAnXCFrameworkIsResolvedAndADynamicBuildEmbedded runs the whole path on
// a library written here: the device build is static and only linked, the
// simulator build is dynamic and is copied into the application.
func TestAnXCFrameworkIsResolvedAndADynamicBuildEmbedded(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("reading an xcframework's Info.plist needs plutil, which is macOS's")
	}
	if _, err := exec.LookPath("plutil"); err != nil {
		t.Skip("plutil is not installed")
	}
	dir := t.TempDir()
	lib := writeXCFramework(t, dir)

	device, err := iosLibrariesFor([]string{lib}, "ios", "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if len(device) != 1 || device[0].dynamic || !strings.HasSuffix(device[0].path, filepath.Join("ios-arm64", "Foo.framework")) {
		t.Fatalf("the device build resolved to %+v", device)
	}

	simulator, err := iosLibrariesFor([]string{lib}, "ios", "simarm64")
	if err != nil {
		t.Fatal(err)
	}
	if len(simulator) != 1 || !simulator[0].dynamic || !strings.Contains(simulator[0].path, "ios-arm64-simulator") {
		t.Fatalf("the simulator build resolved to %+v", simulator)
	}

	app := filepath.Join(dir, "Probe.app")
	if err := embedIOSLibraries(app, device); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(app, "Frameworks")); !os.IsNotExist(err) {
		t.Errorf("a static library was copied into the application: %v", err)
	}
	if err := embedIOSLibraries(app, simulator); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(app, "Frameworks", "Foo.framework", "Foo")); err != nil {
		t.Errorf("the dynamic library is not in the application: %v", err)
	}
}

// TestALibraryThatIsNoneOfTheFourIsRefused keeps a typo from reaching the
// linker as an argument it reads as an object file.
func TestALibraryThatIsNoneOfTheFourIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "foo.zip")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := resolveIOSLibrary(path, "ios", "", "arm64")
	if err == nil || !strings.Contains(err.Error(), ".xcframework") {
		t.Errorf("a .zip was not refused with what is accepted: %v", err)
	}
}

// cameraGraph is an application whose graph imports the camera permission
// package of the runtime at path.
func cameraGraph(path string) *packages.Package {
	camera := &packages.Package{ID: path + "/permission/camera", PkgPath: path + "/permission/camera"}
	return &packages.Package{ID: "app", PkgPath: "app", Imports: map[string]*packages.Package{camera.PkgPath: camera}}
}

// TestAnApplicationThatUsesTheCameraSaysWhy keeps the camera from ending the
// application on iOS: without NSCameraUsageDescription the system kills the
// process at the first use of the camera instead of asking. The sentence is
// the project's when it gives one, and is escaped into the property list.
func TestAnApplicationThatUsesTheCameraSaysWhy(t *testing.T) {
	const runtimePath = "github.com/arandu-io/ayra/engine/app"
	build := &buildInfo{name: "probe", target: "ios", minsdk: 13,
		runtime: runtimePackage{path: runtimePath}, graph: cameraGraph(runtimePath)}

	manifest, err := iosInfoPlist(iosManifestFor(build))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), "<key>NSCameraUsageDescription</key>\n\t<string>Probe uses the camera.</string>") {
		t.Errorf("the default sentence is missing:\n%s", manifest)
	}

	build.placeholders = map[string]string{"NSCameraUsageDescription": "Lê a placa com a câmera & mais"}
	manifest, err = iosInfoPlist(iosManifestFor(build))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), "<string>Lê a placa com a câmera &amp; mais</string>") {
		t.Errorf("the project's sentence is missing or not escaped:\n%s", manifest)
	}
	if strings.Contains(string(manifest), "NSMicrophoneUsageDescription") {
		t.Errorf("a key was declared for a permission nobody imports:\n%s", manifest)
	}

	build.graph = &packages.Package{ID: "app", PkgPath: "app"}
	manifest, err = iosInfoPlist(iosManifestFor(build))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(manifest), "UsageDescription") {
		t.Errorf("an application without the camera declares a usage:\n%s", manifest)
	}
}

// TestAnApplicationThatReadsThePositionSaysWhy writes the "when in use"
// sentence for the location permission package, and never the background one.
func TestAnApplicationThatReadsThePositionSaysWhy(t *testing.T) {
	const runtimePath = "github.com/arandu-io/ayra/engine/app"
	loc := &packages.Package{ID: runtimePath + "/permission/location", PkgPath: runtimePath + "/permission/location"}
	build := &buildInfo{name: "probe", target: "ios", minsdk: 13, runtime: runtimePackage{path: runtimePath},
		graph:        &packages.Package{ID: "app", PkgPath: "app", Imports: map[string]*packages.Package{loc.PkgPath: loc}},
		placeholders: map[string]string{"NSLocationWhenInUseUsageDescription": "Guarda onde cada placa foi lida."}}
	manifest, err := iosInfoPlist(iosManifestFor(build))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manifest), "<key>NSLocationWhenInUseUsageDescription</key>\n\t<string>Guarda onde cada placa foi lida.</string>") {
		t.Errorf("the location sentence is missing:\n%s", manifest)
	}
	if strings.Contains(string(manifest), "NSLocationAlways") {
		t.Errorf("a background location key was declared:\n%s", manifest)
	}
}

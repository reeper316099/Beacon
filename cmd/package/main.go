// Command package turns built beacon binaries into installers. Builds are unsigned (see
// docs/PLATFORMS.md for signing and notarization).
//
//	macOS:   go run ./cmd/package -target darwin  -version 1.2.3 -bin beacon-arm64 -bin beacon-amd64
//	         → Beacon-1.2.3-universal.dmg (a universal Beacon.app)
//	Windows: go run ./cmd/package -target windows -version 1.2.3 -bin beacon.exe
//	         → Beacon-Setup-1.2.3-x64.exe (NSIS, needs makensis) and Beacon-Portable-1.2.3-x64.exe
//	Linux:   go run ./cmd/package -target linux   -version 1.2.3 -bin beacon
//	         → beacon_1.2.3_amd64.deb, beacon-1.2.3.x86_64.rpm (nfpm) and Beacon-1.2.3-linux-x86_64.tar.gz
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"text/template"

	"beacon/internal/icon"
)

type bins []string

func (b *bins) String() string     { return strings.Join(*b, ",") }
func (b *bins) Set(v string) error { *b = append(*b, v); return nil }

var (
	version string
	out     string
)

func main() {
	target := flag.String("target", "", "darwin | windows | linux")
	flag.StringVar(&version, "version", "", "the app version (from the tag)")
	flag.StringVar(&out, "out", "release", "output folder")
	var b bins
	flag.Var(&b, "bin", "a built beacon binary (repeat on macOS for each architecture)")
	flag.Parse()
	if *target == "" || version == "" || len(b) == 0 {
		flag.Usage()
		os.Exit(2)
	}
	must(os.MkdirAll(out, 0o755))
	switch *target {
	case "darwin":
		mac(b)
	case "windows":
		windows(b[0])
	case "linux":
		linux(b[0])
	default:
		fail("unknown target " + *target)
	}
}

func must(err error) {
	if err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	fmt.Fprintln(os.Stderr, "package:", msg)
	os.Exit(1)
}

func run(name string, args ...string) {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	must(cmd.Run())
}

func copyFile(src, dst string, mode os.FileMode) {
	in, err := os.Open(src)
	must(err)
	defer in.Close()
	o, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	must(err)
	_, err = io.Copy(o, in)
	must(err)
	must(o.Close())
}

func write(path, text string, mode os.FileMode) {
	must(os.MkdirAll(filepath.Dir(path), 0o755))
	must(os.WriteFile(path, []byte(text), mode))
}

func fill(tpl string) string {
	var sb strings.Builder
	must(template.Must(template.New("").Parse(tpl)).Execute(&sb, map[string]string{"Version": version}))
	return sb.String()
}

// ---------- macOS ----------

const infoPlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>CFBundleName</key><string>Beacon</string>
	<key>CFBundleDisplayName</key><string>Beacon</string>
	<key>CFBundleIdentifier</key><string>app.beacon.launcher</string>
	<key>CFBundleVersion</key><string>{{.Version}}</string>
	<key>CFBundleShortVersionString</key><string>{{.Version}}</string>
	<key>CFBundleExecutable</key><string>beacon</string>
	<key>CFBundleIconFile</key><string>icon.icns</string>
	<key>CFBundlePackageType</key><string>APPL</string>
	<key>LSMinimumSystemVersion</key><string>11.0</string>
	<key>LSUIElement</key><true/>
	<key>NSHighResolutionCapable</key><true/>
	<key>LSApplicationCategoryType</key><string>public.app-category.productivity</string>
	<key>NSAppleEventsUsageDescription</key><string>Beacon uses AppleScript only for the actions you trigger (e.g. lock, sleep, open Terminal).</string>
	<key>NSHumanReadableCopyright</key><string>Copyright © 2026 Beacon contributors</string>
	<key>CFBundleURLTypes</key>
	<array>
		<dict>
			<key>CFBundleURLName</key><string>Beacon</string>
			<key>CFBundleURLSchemes</key><array><string>beacon</string></array>
		</dict>
	</array>
</dict>
</plist>
`

func mac(b bins) {
	stage := filepath.Join(out, "dmg")
	os.RemoveAll(stage)
	app := filepath.Join(stage, "Beacon.app", "Contents")
	must(os.MkdirAll(filepath.Join(app, "MacOS"), 0o755))
	exe := filepath.Join(app, "MacOS", "beacon")
	if len(b) > 1 {
		run("lipo", append([]string{"-create", "-output", exe}, b...)...)
	} else {
		copyFile(b[0], exe, 0o755)
	}
	write(filepath.Join(app, "Info.plist"), fill(infoPlist), 0o644)
	must(os.MkdirAll(filepath.Join(app, "Resources"), 0o755))
	must(os.WriteFile(filepath.Join(app, "Resources", "icon.icns"), icon.ICNS(icon.Draw()), 0o644))
	// Ad-hoc signature: Apple silicon refuses to run unsigned arm64 code at all.
	run("codesign", "--force", "--deep", "--sign", "-", filepath.Join(stage, "Beacon.app"))
	must(os.Symlink("/Applications", filepath.Join(stage, "Applications")))
	arch := "universal"
	if len(b) == 1 {
		arch = "arm64"
	}
	dmg := filepath.Join(out, fmt.Sprintf("Beacon-%s-%s.dmg", version, arch))
	os.Remove(dmg)
	run("hdiutil", "create", "-volname", "Beacon "+version, "-srcfolder", stage, "-ov", "-format", "UDZO", dmg)
	must(os.RemoveAll(stage))
	fmt.Println("wrote", dmg)
}

// ---------- Windows ----------

const nsis = `Unicode true
!include "MUI2.nsh"
Name "Beacon"
OutFile "Beacon-Setup-{{.Version}}-x64.exe"
InstallDir "$LOCALAPPDATA\Programs\Beacon"
RequestExecutionLevel user
SetCompressor /SOLID lzma
!define MUI_ICON "icon.ico"
!insertmacro MUI_PAGE_DIRECTORY
!insertmacro MUI_PAGE_INSTFILES
!define MUI_FINISHPAGE_RUN "$INSTDIR\Beacon.exe"
!insertmacro MUI_PAGE_FINISH
!insertmacro MUI_UNPAGE_CONFIRM
!insertmacro MUI_UNPAGE_INSTFILES
!insertmacro MUI_LANGUAGE "English"

Section "Install"
  SetOutPath "$INSTDIR"
  File "Beacon.exe"
  File "icon.ico"
  WriteUninstaller "$INSTDIR\Uninstall.exe"
  CreateShortcut "$SMPROGRAMS\Beacon.lnk" "$INSTDIR\Beacon.exe" "" "$INSTDIR\icon.ico"
  WriteRegStr HKCU "Software\Classes\beacon" "" "URL:Beacon"
  WriteRegStr HKCU "Software\Classes\beacon" "URL Protocol" ""
  WriteRegStr HKCU "Software\Classes\beacon\shell\open\command" "" '"$INSTDIR\Beacon.exe" "%1"'
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Beacon" "DisplayName" "Beacon"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Beacon" "DisplayVersion" "{{.Version}}"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Beacon" "Publisher" "Beacon contributors"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Beacon" "DisplayIcon" "$INSTDIR\icon.ico"
  WriteRegStr HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Beacon" "UninstallString" '"$INSTDIR\Uninstall.exe"'
SectionEnd

Section "Uninstall"
  Delete "$INSTDIR\Beacon.exe"
  Delete "$INSTDIR\icon.ico"
  Delete "$INSTDIR\Uninstall.exe"
  Delete "$SMPROGRAMS\Beacon.lnk"
  RMDir "$INSTDIR"
  DeleteRegKey HKCU "Software\Classes\beacon"
  DeleteRegKey HKCU "Software\Microsoft\Windows\CurrentVersion\Uninstall\Beacon"
SectionEnd
`

func windows(bin string) {
	stage := filepath.Join(out, "nsis")
	must(os.MkdirAll(stage, 0o755))
	copyFile(bin, filepath.Join(stage, "Beacon.exe"), 0o755)
	must(os.WriteFile(filepath.Join(stage, "icon.ico"), icon.ICO(icon.Draw()), 0o644))
	write(filepath.Join(stage, "installer.nsi"), fill(nsis), 0o644)
	cmd := exec.Command("makensis", "/V2", "installer.nsi")
	cmd.Dir, cmd.Stdout, cmd.Stderr = stage, os.Stdout, os.Stderr
	must(cmd.Run())
	must(os.Rename(filepath.Join(stage, fmt.Sprintf("Beacon-Setup-%s-x64.exe", version)), filepath.Join(out, fmt.Sprintf("Beacon-Setup-%s-x64.exe", version))))
	copyFile(bin, filepath.Join(out, fmt.Sprintf("Beacon-Portable-%s-x64.exe", version)), 0o755)
	must(os.RemoveAll(stage))
	fmt.Println("wrote the installer and the portable exe")
}

// ---------- Linux ----------

const desktopEntry = `[Desktop Entry]
Type=Application
Name=Beacon
Comment=Local-first, keyboard-first command bar
Exec=beacon %U
Icon=beacon
Terminal=false
Categories=Utility;
MimeType=x-scheme-handler/beacon;
StartupWMClass=Beacon
`

const nfpmConfig = `name: beacon
arch: amd64
platform: linux
version: {{.Version}}
section: utils
priority: optional
maintainer: Beacon contributors <noreply@users.noreply.github.com>
description: Local-first, keyboard-first command bar
license: MIT
homepage: HOMEPAGE
contents:
  - src: STAGE/beacon
    dst: /usr/bin/beacon
    file_info: { mode: 0755 }
  - src: STAGE/beacon.desktop
    dst: /usr/share/applications/beacon.desktop
  - src: STAGE/icon-256.png
    dst: /usr/share/icons/hicolor/256x256/apps/beacon.png
  - src: STAGE/icon-512.png
    dst: /usr/share/icons/hicolor/512x512/apps/beacon.png
overrides:
  deb:
    depends: [libgtk-4-1, libwebkitgtk-6.0-4]
  rpm:
    depends: [gtk4, webkitgtk6.0]
`

func linux(bin string) {
	stage, err := filepath.Abs(filepath.Join(out, "linux"))
	must(err)
	must(os.MkdirAll(stage, 0o755))
	copyFile(bin, filepath.Join(stage, "beacon"), 0o755)
	write(filepath.Join(stage, "beacon.desktop"), desktopEntry, 0o644)
	img := icon.Draw()
	for _, s := range []int{256, 512} {
		must(os.WriteFile(filepath.Join(stage, fmt.Sprintf("icon-%d.png", s)), icon.PNG(img, s), 0o644))
	}
	homepage := os.Getenv("HOMEPAGE")
	if homepage == "" {
		homepage = "https://github.com"
	}
	cfg := strings.NewReplacer("STAGE", stage, "HOMEPAGE", homepage).Replace(fill(nfpmConfig))
	write(filepath.Join(stage, "nfpm.yaml"), cfg, 0o644)
	for _, p := range []string{"deb", "rpm"} {
		run("go", "run", "github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.49.0", "pkg", "--packager", p, "--config", filepath.Join(stage, "nfpm.yaml"), "--target", out)
	}
	// A plain archive for distributions without deb/rpm (it needs GTK 4 and WebKitGTK 6 installed).
	tgz := filepath.Join(out, fmt.Sprintf("Beacon-%s-linux-x86_64.tar.gz", version))
	run("tar", "-C", stage, "-czf", tgz, "beacon", "beacon.desktop", "icon-256.png")
	must(os.RemoveAll(stage))
	fmt.Println("wrote the Linux packages")
}

// Command make-icon writes the app icon: a 1024 px PNG, and with -all also the macOS .icns, Windows
// .ico and Linux PNG sizes the packaging needs.
//
//	go run ./cmd/make-icon -out build/icon.png [-all]
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"beacon/internal/icon"
)

func main() {
	out := flag.String("out", "build/icon.png", "the 1024 px PNG to write")
	all := flag.Bool("all", false, "also write icon.icns, icon.ico and the Linux PNG sizes next to it")
	flag.Parse()
	img := icon.Draw()
	must(os.MkdirAll(filepath.Dir(*out), 0o755))
	must(os.WriteFile(*out, icon.PNG(img, 1024), 0o644))
	if *all {
		base := strings.TrimSuffix(*out, filepath.Ext(*out))
		must(os.WriteFile(base+".icns", icon.ICNS(img), 0o644))
		must(os.WriteFile(base+".ico", icon.ICO(img), 0o644))
		for _, s := range []int{16, 32, 48, 64, 128, 256, 512} {
			must(os.WriteFile(fmt.Sprintf("%s-%d.png", base, s), icon.PNG(img, s), 0o644))
		}
	}
	fmt.Println("wrote", *out)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

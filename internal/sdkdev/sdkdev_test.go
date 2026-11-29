package sdkdev

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"beacon/internal/extensions"
)

func TestScaffoldAndRunDev(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-ext")
	if err := Scaffold(dir, "my-ext", "My Extension"); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if _, err := extensions.ParseManifest(raw); err != nil {
		t.Fatal(err)
	}
	var log []string
	items, err := RunDev(dir, "Ada", func(s string) { log = append(log, s) })
	if err != nil || len(items) == 0 || items[0].Title != "Hello, Ada!" || items[0].Primary.Kind != "copy" ||
		!strings.Contains(strings.Join(log, "\n"), "item(s)") {
		t.Fatal(items, err, log)
	}
	if p, _ := items[0].Primary.Payload.(map[string]any); p["text"] != "Hello, Ada!" {
		t.Fatal(items[0].Primary.Payload)
	}
	if err := Scaffold(filepath.Join(t.TempDir(), "x"), "Bad Id", "x"); err == nil || !strings.Contains(err.Error(), "id must be") {
		t.Fatal(err)
	}
}

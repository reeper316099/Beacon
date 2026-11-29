// Package sdkdev is the extension author's tooling: scaffold a new extension and run it locally in
// the same sandbox the app uses (`beacon ext new`, `beacon ext dev`).
package sdkdev

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"beacon/internal/core"
	"beacon/internal/extensions"
	"beacon/sdk"
)

var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,39}$`)

// Scaffold writes a new extension folder from the template.
func Scaffold(dir, id, name string) error {
	if !idRe.MatchString(id) {
		return errors.New("id must be 2-40 chars: a-z, 0-9, -")
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	raw, err := sdk.Template.ReadFile("template/manifest.json")
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	m["id"], m["name"] = id, name
	m["commands"] = []any{map[string]any{"keyword": strings.SplitN(id, "-", 2)[0], "title": name}}
	b, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), append(b, '\n'), 0o644); err != nil {
		return err
	}
	code, err := sdk.Template.ReadFile("template/index.js")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "index.js"), code, 0o644); err != nil {
		return err
	}
	readme := fmt.Sprintf("# %s\n\nA Beacon extension. Test it with:\n\n    beacon ext dev %s \"<query>\"\n\n"+
		"Install by copying this folder into Beacon's extensions folder, then type `ext` in the launcher to enable it.\n"+
		"The extension is not signed; only share it with people who trust you.\n", name, dir)
	return os.WriteFile(filepath.Join(dir, "README.md"), []byte(readme), 0o644)
}

var fakes = map[string]any{
	"clipboard.read": "FAKE CLIPBOARD",
	"storage.get":    nil,
	"fs.read":        "FAKE FILE",
	"exec":           map[string]any{"code": 0, "stdout": "fake", "stderr": ""},
	"fetch":          map[string]any{"status": 200, "body": "fake"},
}

// RunDev loads the extension in the app's sandbox and runs query. Capability calls are checked
// against the manifest's permissions and answered with harmless fakes (and logged), so you can see
// exactly what the extension asks for.
func RunDev(dir, text string, log func(string)) ([]core.ResultItem, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	m, err := extensions.ParseManifest(raw)
	if err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	code, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(m.Main)))
	if err != nil {
		return nil, err
	}
	grants := extensions.NewGrants(m.Permissions, nil)
	sb, err := extensions.NewSandbox(extensions.SandboxOptions{Code: string(code), OnCall: func(op, argsJSON string) string {
		var args []any
		json.Unmarshal([]byte(argsJSON), &args)
		first := ""
		if len(args) > 0 {
			first = fmt.Sprint(args[0])
		}
		check := op
		if strings.HasPrefix(op, "storage") {
			check = "storage"
		}
		reason := grants.Check(extensions.Op{Op: check, Path: first, File: first, URL: first})
		shown := argsJSON[:min(80, len(argsJSON))]
		var reply map[string]any
		if reason != "" {
			log(fmt.Sprintf("  ctx.%s(%s) → DENIED: %s", op, shown, reason))
			reply = map[string]any{"ok": false, "error": "permission denied: " + reason}
		} else {
			log(fmt.Sprintf("  ctx.%s(%s) → allowed (fake result)", op, shown))
			reply = map[string]any{"ok": true, "value": fakes[op]}
		}
		b, _ := json.Marshal(reply)
		return string(b)
	}})
	if err != nil {
		return nil, err
	}
	defer sb.Close()
	v, err := sb.Invoke("query", []any{map[string]any{"text": text, "terms": strings.Fields(text)}})
	if err != nil {
		return nil, err
	}
	items := extensions.SanitizeItems(m.ID, v)
	log(fmt.Sprintf("%d item(s)", len(items)))
	for _, i := range items {
		line := "  • " + i.Title
		if i.Subtitle != "" {
			line += " — " + i.Subtitle
		}
		log(line + "  [" + i.Primary.Kind + "]")
	}
	return items, nil
}

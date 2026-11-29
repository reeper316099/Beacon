package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"beacon/internal/api"
	"beacon/internal/cli"
)

func TestAPIAndCLI(t *testing.T) {
	dir := t.TempDir()
	var calls []string
	s, err := api.Start(dir, api.Handlers{
		Toggle: func() { calls = append(calls, "toggle") }, Show: func() { calls = append(calls, "show") },
		Hide: func() { calls = append(calls, "hide") }, Reload: func() { calls = append(calls, "reload") },
		Status: func() any { return map[string]any{"version": "1.0.0"} },
		Query:  func(text string) []any { return []any{map[string]any{"title": "Hit " + text, "provider": "apps"}} },
		Run: func(script string, args []string) any {
			return map[string]any{"ok": script == "good", "exitCode": 3, "output": "ran " + script + " " + strings.Join(args, ","), "error": ""}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	st, _ := os.Stat(filepath.Join(dir, "runtime", "api.json"))
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatal(st.Mode())
	}
	base := fmt.Sprintf("http://127.0.0.1:%d/v1/", s.Info.Port)
	do := func(method, path, body string, hdr map[string]string) int {
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		for k, v := range hdr {
			if k == "Host" {
				req.Host = v
			} else {
				req.Header.Set(k, v)
			}
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	auth := "Bearer " + s.Info.Token
	for name, c := range map[string]struct {
		hdr  map[string]string
		code int
	}{
		"no token":  {nil, 401},
		"bad token": {map[string]string{"Authorization": "Bearer nope"}, 401},
		"origin":    {map[string]string{"Authorization": auth, "Origin": "https://evil.example"}, 403},
		"rebinding": {map[string]string{"Authorization": auth, "Host": "evil.example"}, 403},
		"good":      {map[string]string{"Authorization": auth}, 200},
	} {
		if got := do("POST", "toggle", "", c.hdr); got != c.code {
			t.Errorf("%s: %d want %d", name, got, c.code)
		}
	}
	if do("POST", "query", `{"text":5}`, map[string]string{"Authorization": auth}) != 400 ||
		do("POST", "run", `{"script":"x","args":[1]}`, map[string]string{"Authorization": auth}) != 400 ||
		do("POST", "query", `{"text":"`+strings.Repeat("x", 600)+`"}`, map[string]string{"Authorization": auth}) != 400 {
		t.Fatal("validation")
	}

	t.Setenv("BEACON_DATA_DIR", dir)
	var out, errb bytes.Buffer
	if code := cli.Run([]string{"show"}, &out, &errb); code != 0 {
		t.Fatal(code, errb.String())
	}
	out.Reset()
	cli.Run([]string{"status"}, &out, &errb)
	var stat map[string]any
	if json.Unmarshal(out.Bytes(), &stat); stat["version"] != "1.0.0" {
		t.Fatal(out.String())
	}
	out.Reset()
	cli.Run([]string{"query", "fire", "fox"}, &out, &errb)
	if strings.TrimSpace(out.String()) != "Hit fire fox  [apps]" {
		t.Fatal(out.String())
	}
	out.Reset()
	if code := cli.Run([]string{"run", "good", "--", "a b", "c"}, &out, &errb); code != 0 || strings.TrimSpace(out.String()) != "ran good a b,c" {
		t.Fatal(code, out.String())
	}
	if code := cli.Run([]string{"run", "bad"}, &out, &errb); code != 3 {
		t.Fatal(code)
	}
	if code := cli.Run([]string{"bogus"}, &out, &errb); code != 2 {
		t.Fatal(code)
	}
	t.Setenv("BEACON_DATA_DIR", t.TempDir())
	errb.Reset()
	if code := cli.Run([]string{"show"}, &out, &errb); code != 1 || !strings.Contains(errb.String(), "not running") {
		t.Fatal(code, errb.String())
	}
	if strings.Join(calls, ",") != "toggle,show" {
		t.Fatal(calls)
	}
}

// Command measure-app launches a Beacon build (Electron or Go) with the same test data, waits until
// it is ready, lets it settle, and reports start-up time and idle memory of every process it uses.
//
//	go run ./cmd/measure-app -files <dir> -apps <fixture.json> -- <app binary> [args...]
//
// Memory is the private footprint (macOS `footprint`, Linux PSS, Windows private bytes), summed over
// the app's process tree plus, on macOS, the WebKit helper processes it starts (they are not its
// children).
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type proc struct {
	pid, ppid int
	cmd       string
}

func processes() []proc {
	out, err := exec.Command("ps", "-axo", "pid=,ppid=,comm=").Output()
	check(err)
	var ps []proc
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Fields(l)
		if len(f) < 3 {
			continue
		}
		pid, _ := strconv.Atoi(f[0])
		ppid, _ := strconv.Atoi(f[1])
		ps = append(ps, proc{pid, ppid, strings.Join(f[2:], " ")})
	}
	return ps
}

func webkit(ps []proc) map[int]bool {
	m := map[int]bool{}
	for _, p := range ps {
		if strings.Contains(p.cmd, "com.apple.WebKit") {
			m[p.pid] = true
		}
	}
	return m
}

var footRe = regexp.MustCompile(`Footprint:\s+([\d.]+)\s+(KB|MB|GB)`)

func footprintMB(pid int) float64 {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("footprint", "-p", strconv.Itoa(pid)).Output()
		if m := footRe.FindStringSubmatch(string(out)); err == nil && m != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			return v * map[string]float64{"KB": 1.0 / 1024, "MB": 1, "GB": 1024}[m[2]]
		}
	case "linux":
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
		if m := regexp.MustCompile(`Pss:\s+(\d+) kB`).FindStringSubmatch(string(b)); err == nil && m != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			return v / 1024
		}
	case "windows":
		out, err := exec.Command("powershell", "-NoProfile", "-Command", fmt.Sprintf("(Get-Process -Id %d).PrivateMemorySize64", pid)).Output()
		if v, e := strconv.ParseFloat(strings.TrimSpace(string(out)), 64); err == nil && e == nil {
			return v / (1 << 20)
		}
	}
	return 0
}

func main() {
	files := flag.String("files", "", "folder to index as the files root")
	apps := flag.String("apps", "", "apps fixture (JSON)")
	settle := flag.Duration("settle", 20*time.Second, "idle time before measuring memory")
	flag.Parse()
	if flag.NArg() == 0 {
		fmt.Fprintln(os.Stderr, "usage: measure-app [-files dir] [-apps fixture.json] -- <app> [args...]")
		os.Exit(2)
	}
	data, err := os.MkdirTemp("", "beacon-measure-")
	check(err)
	defer os.RemoveAll(data)
	cfg := filepath.Join(data, "config")
	os.MkdirAll(cfg, 0o755)
	os.WriteFile(filepath.Join(cfg, "settings.json"), []byte(`{"onboarded":true,"hotkey":"Ctrl+Alt+Shift+F11","hideOnBlur":false,"theme":"system","accent":"#7c8cff","display":"primary"}`), 0o644)
	if *files != "" {
		j, _ := json.Marshal(map[string]any{"source": "builtin", "roots": []string{*files}, "maxFiles": 100000})
		os.WriteFile(filepath.Join(cfg, "files.json"), j, 0o644)
	}
	before := webkit(processes())
	cmd := exec.Command(flag.Arg(0), flag.Args()[1:]...)
	cmd.Env = append(os.Environ(), "BEACON_E2E=1", "BEACON_DATA_DIR="+data, "BEACON_CACHE_DIR="+filepath.Join(data, "cache"),
		"BEACON_E2E_LOG="+filepath.Join(data, "launches.jsonl"))
	if *apps != "" {
		cmd.Env = append(cmd.Env, "BEACON_APPS_FIXTURE="+*apps)
	}
	start := time.Now()
	check(cmd.Start())
	defer cmd.Process.Kill()

	// Ready = the API answers and both the app index and the file index are built.
	var ready time.Duration
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(data, "runtime", "api.json"))
		if err != nil {
			continue
		}
		var info struct {
			Port  int    `json:"port"`
			Token string `json:"token"`
		}
		if json.Unmarshal(b, &info) != nil {
			continue
		}
		st := status(info.Port, info.Token)
		perf, _ := st["perf"].(map[string]any)
		fs, _ := perf["files"].(map[string]any)
		if perf != nil && perf["worker"] != nil && (*files == "" || (fs != nil && fs["scanning"] == false && fs["size"].(float64) > 0)) {
			ready = time.Since(start)
			break
		}
	}
	if ready == 0 {
		fmt.Fprintln(os.Stderr, "app did not become ready")
		os.Exit(1)
	}
	time.Sleep(*settle)
	ps := processes()
	pids := map[int]bool{cmd.Process.Pid: true}
	for grew := true; grew; {
		grew = false
		for _, p := range ps {
			if pids[p.ppid] && !pids[p.pid] {
				pids[p.pid] = true
				grew = true
			}
		}
	}
	for pid := range webkit(ps) {
		if !before[pid] {
			pids[pid] = true
		}
	}
	total := 0.0
	for pid := range pids {
		total += footprintMB(pid)
	}
	j, _ := json.Marshal(map[string]any{"readyMs": ready.Milliseconds(), "processes": len(pids), "memoryMB": int(total + 0.5)})
	fmt.Println(string(j))
}

func status(port int, token string) map[string]any {
	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/v1/status", port), nil)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	var m map[string]any
	json.NewDecoder(res.Body).Decode(&m)
	return m
}

// Minimal relay: Claude Code OTLP logs (HTTP/JSON) -> Server-Sent Events -> browser.
package main

import (
	"compress/gzip"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// --- OTLP JSON (only the fields we need) ---

type kv struct {
	Key   string         `json:"key"`
	Value map[string]any `json:"value"` // e.g. {"stringValue":"x"} or {"intValue":"3"}
}

type otlpLogs struct {
	ResourceLogs []struct {
		ScopeLogs []struct {
			LogRecords []struct {
				TimeUnixNano string         `json:"timeUnixNano"`
				Body         map[string]any `json:"body"`
				Attributes   []kv           `json:"attributes"`
			} `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

// Event is what we push to the dashboard.
type Event struct {
	Time  string         `json:"time"`
	Name  string         `json:"name"`
	Attrs map[string]any `json:"attrs"`
}

// --- SSE fan-out ---

var (
	mu      sync.Mutex
	clients = map[chan Event]struct{}{}
)

// broadcast never blocks: a slow dashboard drops events instead of
// stalling the OTLP response to Claude Code.
func broadcast(e Event) {
	mu.Lock()
	defer mu.Unlock()
	for ch := range clients {
		select {
		case ch <- e:
		default:
		}
	}
}

func eventsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)

	ch := make(chan Event, 64)
	mu.Lock()
	clients[ch] = struct{}{}
	mu.Unlock()
	defer func() {
		mu.Lock()
		delete(clients, ch)
		mu.Unlock()
		log.Println("dashboard disconnected")
	}()

	if err := rc.Flush(); err != nil {
		return
	}
	log.Println("dashboard connected")

	for {
		select {
		case <-r.Context().Done():
			return
		case e := <-ch:
			b, err := json.Marshal(e)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", b)
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

// --- OTLP receiver ---

func firstValue(v map[string]any) any {
	for _, x := range v {
		return x
	}
	return nil
}

func logsHandler(w http.ResponseWriter, r *http.Request) {
	var body io.Reader = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		body = gz
	}

	var req otlpLogs
	if err := json.NewDecoder(body).Decode(&req); err != nil {
		http.Error(w, "expected OTLP JSON: "+err.Error(), 400)
		return
	}

	for _, rl := range req.ResourceLogs {
		for _, sl := range rl.ScopeLogs {
			for _, lr := range sl.LogRecords {
				e := Event{Time: lr.TimeUnixNano, Attrs: map[string]any{}}
				for _, a := range lr.Attributes {
					e.Attrs[a.Key] = firstValue(a.Value)
				}
				e.Name, _ = firstValue(lr.Body).(string) // e.g. "claude_code.tool_result"
				log.Println("event:", e.Name)
				broadcast(e)
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte("{}"))
}

// --- hooks receiver ---

// hooksHandler takes Claude Code HTTP hooks (configured in claude-hooks.json). OTel logs have no
// event for "a permission prompt is showing" — tool_decision only arrives after it's answered —
// so hooks are how the dashboard learns an agent is blocked on a human. Each hook's JSON input
// is forwarded as an event named "hook.<hook_event_name>".
func hooksHandler(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		http.Error(w, "hooks are only accepted from this machine", http.StatusForbidden)
		return
	}
	// Claude Code sends no Origin; a browser always does on a cross-site POST. Refuse those.
	if o := r.Header.Get("Origin"); r.Method != http.MethodPost || (o != "" && o != "http://"+r.Host) {
		http.Error(w, "POST from Claude Code only", http.StatusForbidden)
		return
	}
	var in map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
		http.Error(w, "expected hook JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	now := time.Now()
	name, _ := in["hook_event_name"].(string)
	attrs := map[string]any{"event.timestamp": now.UTC().Format(time.RFC3339Nano)}
	for k, v := range in {
		switch k {
		case "hook_event_name":
		case "session_id":
			attrs["session.id"] = v // same key the OTel events use
		default:
			attrs[k] = v
		}
	}
	log.Println("hook:", name)
	broadcast(Event{Time: strconv.FormatInt(now.UnixNano(), 10), Name: "hook." + name, Attrs: attrs})
	// Empty 2xx = success with no decision, so permission prompts still go to the user.
	w.WriteHeader(http.StatusNoContent)
}

// --- launcher: open a tracked `claude` session in a terminal app (macOS) ---

// telemetryEnv is passed straight to the launched session, so it needs no /status approval.
var telemetryEnv = []string{
	"CLAUDE_CODE_ENABLE_TELEMETRY=1",
	"OTEL_LOGS_EXPORTER=otlp",
	"OTEL_EXPORTER_OTLP_PROTOCOL=http/json",
	"OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318",
	"OTEL_LOGS_EXPORT_INTERVAL=1000",
	"OTEL_LOG_USER_PROMPTS=1",
	"OTEL_LOG_TOOL_DETAILS=1",
}

var launchDir string

// claudeCmd is the same for every terminal: telemetry env + claude, plus the hooks file that
// reports "needs input" moments (see hooksHandler). Set once in main.
var claudeCmd string

func buildClaudeCmd(hooksFile string) string {
	cmd := "export " + strings.Join(telemetryEnv, " ") + "; claude"
	if _, err := os.Stat(hooksFile); err == nil {
		cmd += " --settings " + shq(hooksFile)
	} else {
		log.Println("no", hooksFile, "- launched sessions won't report when they need input")
	}
	return cmd
}

// shq single-quotes s for a POSIX shell.
func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// asq quotes s as an AppleScript string literal.
func asq(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s) + `"`
}

func userShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	return "/bin/zsh"
}

type terminal struct {
	ID, Name string
	Apps     []string                   // bundle names to look for; first match = installed
	Cmd      func(dir string) *exec.Cmd // builds the launch command
}

// Apps that take a program on the command line run "$SHELL -lic <claudeCmd>" (login + interactive
// so `claude` is on PATH and the window closes when claude exits). Terminal and iTerm2 are
// scripted instead and type the command into a normal shell, which stays open afterwards.
var terminals = []terminal{
	{"ghostty", "Ghostty", []string{"Ghostty"}, ghosttyWindow},
	{"ghostty-tab", "Ghostty (new tab)", []string{"Ghostty"}, ghosttyTab},
	{"iterm", "iTerm2", []string{"iTerm"}, func(dir string) *exec.Cmd {
		return exec.Command("osascript",
			"-e", `tell application "iTerm"`,
			"-e", `activate`,
			"-e", `set w to (create window with default profile)`,
			"-e", `tell current session of w to write text `+asq("cd "+shq(dir)+" && "+claudeCmd),
			"-e", `end tell`)
	}},
	{"terminal", "Terminal", []string{"Utilities/Terminal"}, func(dir string) *exec.Cmd {
		return exec.Command("osascript",
			"-e", `tell application "Terminal" to do script `+asq("cd "+shq(dir)+" && "+claudeCmd),
			"-e", `tell application "Terminal" to activate`)
	}},
	{"wezterm", "WezTerm", []string{"WezTerm"}, func(dir string) *exec.Cmd {
		return exec.Command("open", "-na", "WezTerm", "--args", "start", "--cwd", dir, "--", userShell(), "-lic", claudeCmd)
	}},
	{"kitty", "kitty", []string{"kitty"}, func(dir string) *exec.Cmd {
		return exec.Command("open", "-na", "kitty", "--args", "--directory", dir, userShell(), "-lic", claudeCmd)
	}},
	{"alacritty", "Alacritty", []string{"Alacritty"}, func(dir string) *exec.Cmd {
		return exec.Command("open", "-na", "Alacritty", "--args", "--working-directory", dir, "-e", userShell(), "-lic", claudeCmd)
	}},
}

// ghosttyWindow starts a new Ghostty instance (one window) running claude. `-e` must come last:
// everything after it is the command, not config flags.
func ghosttyWindow(dir string) *exec.Cmd {
	return exec.Command("open", "-na", "Ghostty", "--args", "--working-directory="+dir, "-e", userShell(), "-lic", claudeCmd)
}

// ghosttyTab opens a tab in the front window of the running Ghostty, using Ghostty's own
// AppleScript dictionary (Ghostty.sdef, in 1.4). That needs the macOS Automation permission
// (relay's app -> Ghostty), not Accessibility, since nothing is typed with System Events.
// If Ghostty isn't running it opens a new window instead; if it has no window, the script does.
func ghosttyTab(dir string) *exec.Cmd {
	if out, _ := exec.Command("osascript", "-e", `application "Ghostty" is running`).Output(); strings.TrimSpace(string(out)) != "true" {
		return ghosttyWindow(dir)
	}
	return exec.Command("osascript",
		"-e", `tell application "Ghostty"`,
		"-e", `set cfg to new surface configuration`,
		"-e", `set initial working directory of cfg to `+asq(dir),
		"-e", `set command of cfg to `+asq(shq(userShell())+" -lic "+shq(claudeCmd)),
		"-e", `if (count of windows) > 0 then`,
		"-e", `new tab in front window with configuration cfg`,
		"-e", `else`,
		"-e", `new window with configuration cfg`,
		"-e", `end if`,
		"-e", `activate`,
		"-e", `end tell`)
}

// launchHint turns known osascript failures into something the user can act on.
func launchHint(t *terminal, out string) string {
	switch {
	case strings.Contains(out, "-1743"):
		return "macOS didn't let the relay control " + t.Apps[0] + ". Allow it in System Settings > Privacy & Security > Automation " +
			"(turn on " + t.Apps[0] + " under the app that runs the relay, e.g. your terminal), then try again."
	case t.ID == "ghostty-tab":
		return "Ghostty's AppleScript failed. It needs Ghostty 1.4+ and macos-applescript not set to false in your Ghostty config. " +
			"Pick \"Ghostty\" to open a new window instead."
	}
	return ""
}

// ghosttyConfigProblem runs `ghostty +validate-config` on the user's own config. Errors there show
// up as Ghostty's "Configuration Errors" dialog in every new Ghostty instance, which looks like a
// launch failure but isn't one.
func ghosttyConfigProblem() string {
	home, _ := os.UserHomeDir()
	for _, root := range []string{"/Applications", home + "/Applications"} {
		bin := root + "/Ghostty.app/Contents/MacOS/ghostty"
		if _, err := os.Stat(bin); err != nil {
			continue
		}
		out, err := exec.Command(bin, "+validate-config").CombinedOutput()
		if err == nil {
			return ""
		}
		return strings.TrimSpace(strings.ReplaceAll(string(out), "\x00", ""))
	}
	return ""
}

func installed(t terminal) bool {
	home, _ := os.UserHomeDir()
	for _, app := range t.Apps {
		for _, root := range []string{"/Applications", "/System/Applications", home + "/Applications"} {
			if _, err := os.Stat(root + "/" + app + ".app"); err == nil {
				return true
			}
		}
	}
	return false
}

// launchHandler: GET lists installed terminals; POST {"terminal": id} opens one.
// It only answers requests from this machine, and POSTs only from the dashboard's own origin:
// the relay listens on every interface with no auth, so otherwise anyone on the network (or any
// web page, via a cross-site POST) could start processes here. Only listed terminals and the fixed
// command can run; the request picks nothing else.
func launchHandler(w http.ResponseWriter, r *http.Request) {
	host, _, _ := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		http.Error(w, "launch is only allowed from this machine", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")

	if r.Method == http.MethodGet {
		list := []map[string]string{}
		for _, t := range terminals {
			if installed(t) {
				list = append(list, map[string]string{"id": t.ID, "name": t.Name})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"dir": launchDir, "terminals": list})
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "GET or POST only", http.StatusMethodNotAllowed)
		return
	}
	if r.Header.Get("Origin") != "http://"+r.Host {
		http.Error(w, "cross-origin launch refused", http.StatusForbidden)
		return
	}
	var req struct{ Terminal string }
	json.NewDecoder(io.LimitReader(r.Body, 1024)).Decode(&req)
	var t *terminal
	for i := range terminals {
		if terminals[i].ID == req.Terminal && installed(terminals[i]) {
			t = &terminals[i]
		}
	}
	if t == nil {
		http.Error(w, "unknown or not installed terminal: "+req.Terminal, http.StatusBadRequest)
		return
	}
	if out, err := t.Cmd(launchDir).CombinedOutput(); err != nil {
		log.Printf("launch in %s failed: %v: %s", t.Name, err, out)
		msg := "could not open " + t.Name + ": " + strings.TrimSpace(string(out))
		if hint := launchHint(t, string(out)); hint != "" {
			msg += "\n" + hint
		}
		http.Error(w, msg, http.StatusInternalServerError)
		return
	}
	log.Printf("launched tracked claude session in %s (%s)", t.Name, launchDir)
	resp := map[string]string{"dir": launchDir, "terminal": t.Name}
	if t.Apps[0] == "Ghostty" {
		if p := ghosttyConfigProblem(); p != "" {
			log.Println("ghostty config errors:", p)
			resp["warning"] = "Ghostty's own config has errors (that's the Configuration Errors dialog, not the launch). " +
				"Fix them in your Ghostty config file (check with `ghostty +validate-config`): " + p
		}
	}
	json.NewEncoder(w).Encode(resp)
}

func main() {
	cwd, _ := os.Getwd()
	flag.StringVar(&launchDir, "launch-dir", cwd, "working directory for sessions started with the Launch button")
	flag.Parse()
	claudeCmd = buildClaudeCmd(filepath.Join(cwd, "claude-hooks.json"))

	http.HandleFunc("/v1/logs", logsHandler)
	http.HandleFunc("/v1/hooks", hooksHandler)
	http.HandleFunc("/events", eventsHandler)
	http.HandleFunc("/launch", launchHandler)
	http.Handle("/", http.FileServer(http.Dir("web")))
	if *devMode {
		startDev("web") // see dev.go
	}

	log.Println("relay on", *addr, " (OTLP: /v1/logs, SSE: /events, launch dir:", launchDir+")")
	log.Fatal(http.ListenAndServe(*addr, nil))
}

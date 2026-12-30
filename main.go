package main

import (
	"flag"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"
)

// version is set at build time: -ldflags "-X main.version=v1.2.3"
var version = "dev"

func main() {
	cleanupOldExecutable()
	if len(os.Args) > 1 && os.Args[1] == "update" {
		if err := runUpdate(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "paseo-tui update:", err)
			os.Exit(1)
		}
		return
	}

	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "Usage: paseo-tui [flags]\n       paseo-tui update [--check] [--stable | --allow-cross-built]\n\nFlags:")
		flag.PrintDefaults()
	}
	host := flag.String("host", "", "daemon endpoint (host:port, tcp://, ssh, or pairing URL), e.g. 192.168.1.20:6767")
	home := flag.String("home", "", "local daemon home (default ~/.paseo)")
	node := flag.String("node", "", "JavaScript runtime for the bridge (default: node on PATH, else Paseo's built-in runtime)")
	bridge := flag.String("bridge", "", "path to paseo-bridge.mjs (default: the copy embedded in this binary)")
	nativeTSP := flag.Bool("tsp", false, "use experimental native Tern Surface Protocol UI; falls back to terminal UI when unsupported")
	showVersion := flag.Bool("version", false, "print version")
	noUpdateCheck := flag.Bool("no-update-check", false, "don't check for remote updates (local installed-build notice still works; also: "+noCheckEnv+"=1)")
	flag.Parse()
	updateCheck = !*noUpdateCheck

	if *showVersion {
		fmt.Println("paseo-tui", version)
		return
	}
	nodePath, nodeEnv, err := resolveNode(*node)
	if err != nil {
		fmt.Fprintln(os.Stderr, "paseo-tui:", err)
		os.Exit(1)
	}
	script, err := resolveBridge(*bridge)
	if err != nil {
		fmt.Fprintln(os.Stderr, "paseo-tui: bridge:", err)
		os.Exit(1)
	}
	cfg := BridgeConfig{Node: nodePath, Env: nodeEnv, Script: script, HostLabel: "local"}
	switch {
	case *host != "":
		cfg.Args, cfg.HostLabel = []string{"--host", *host}, *host
	case *home != "":
		cfg.Args, cfg.HostLabel = []string{"--home", *home}, *home
	}

	watcher := newBinaryWatcher()
	resume := readResumeSelection()
	dismissed := ""
	restartError := ""
	for {
		model := NewModel(cfg)
		model.binaryWatcher = watcher
		model.resumeSelection = resume
		model.dismissedRestart = dismissed
		if restartError != "" {
			model.setStatus(restartError, true)
		}
		if resume != nil {
			model.startupDone = true
			model.selectedID = resume.Agent
		}
		var final tea.Model
		var err error
		startedNative := false
		if *nativeTSP {
			final, startedNative, err = runTSPProgram(model)
			if !startedNative {
				fmt.Fprintln(os.Stderr, "paseo-tui: native TSP unavailable; using terminal UI:", err)
				*nativeTSP = false
			}
		}
		if !startedNative {
			p := tea.NewProgram(model, tea.WithAltScreen(), tea.WithMouseCellMotion())
			final, err = p.Run()
			fmt.Print("\x1b]2;\x07") // clear the title after Bubble Tea restores the terminal
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "paseo-tui:", err)
			os.Exit(1)
		}
		result, ok := final.(Model)
		if !ok || result.restartRequest == nil {
			return
		}
		request := result.restartRequest
		closeBridgeForRestart(result.br)
		// A second update might have replaced the candidate while the UI
		// was shutting down. Never launch a different, unapproved build.
		if watcher == nil || !replacementStillInstalled(watcher.path, request.candidate) {
			restartError = "Installed build changed during restart; reopened the current session"
			resume = &request.resume
			continue
		}
		started, err := executeRestart(watcher.path, os.Args, resumeEnvironment(request.resume))
		if err != nil {
			if !started {
				resume, dismissed = &request.resume, request.candidate.digest
				restartError = "Restart failed; reopened current session: " + titleSafe(err.Error(), 160)
				continue
			}
			fmt.Fprintln(os.Stderr, "paseo-tui restart:", err)
			os.Exit(1)
		}
		return // Windows: replacement exited; Unix exec does not return.
	}
}

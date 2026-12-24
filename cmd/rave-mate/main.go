// Command rave-mate is the cross-platform native companion for rave.page. Modes:
//
//	rave-mate                     windowed (tray + window); Linux with the headless service
//	                              running: opens THAT service's window instead (attach)
//	rave-mate --service|--headless   headless daemon (no window; logs to stderr)
//	rave-mate --takeover          windowed, displacing a running headless service
//	rave-mate worker <type>       a job worker subprocess (spawned by the daemon)
//	rave-mate feature <name>      a feature-host subprocess (spawned by the daemon)
//	rave-mate install|uninstall|status   OS service management
//	rave-mate install-desktop [--exec <path>] | uninstall-desktop   Linux launcher (.desktop + icon)
//	rave-mate ctl <cmd>           control a running instance
//	                             (status/logs/show/tab/quit/resize/click/tap/type/read/set/screenshot/screenshot-region/screenshot-vr)
//
// See CLAUDE.md.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"rave.page/mate/internal/app"
	"rave.page/mate/internal/config"
	"rave.page/mate/internal/cuewriteback"
	"rave.page/mate/internal/elevate"
	"rave.page/mate/internal/featurehost"
	"rave.page/mate/internal/guardian"
	"rave.page/mate/internal/logbus"
	"rave.page/mate/internal/musiclib"
	"rave.page/mate/internal/serato"
	"rave.page/mate/internal/service"
	"rave.page/mate/internal/session/sources/rekordboxsrc"
	"rave.page/mate/internal/shared/selfupdate"
	"rave.page/mate/internal/sysexec"
	"rave.page/mate/internal/traktormap"
	"rave.page/mate/internal/traktorqml"
	"rave.page/mate/internal/version"
	"rave.page/mate/internal/virtualdj"
	"rave.page/mate/internal/worker"
)

func main() {
	// When launched by the Windows SCM, run the service handler and nothing else.
	if service.RunWindowsServiceIfNeeded(func(ctx context.Context) error { return app.RunCtx(ctx, true) }) {
		return
	}

	// Subcommands run before flag parsing. A custom-scheme deeplink (ravepage://…) is
	// NOT a subcommand and falls through to the default app path, which extracts it.
	if args := os.Args[1:]; len(args) > 0 {
		switch args[0] {
		case "worker":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "usage: rave-mate worker <type>")
				os.Exit(2)
			}
			sysexec.SetProcName("rmate-" + args[1]) // Linux comm: rmate-probe / rmate-transcode …
			os.Exit(worker.RunWorker(args[1]))
		case "feature":
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "usage: rave-mate feature <name>")
				os.Exit(2)
			}
			sysexec.SetProcName("rmate-" + args[1]) // Linux comm: rmate-player / rmate-traktor …
			os.Exit(featurehost.RunFeature(args[1]))
		case "guardian": // crash supervisor child (spawned by the app; not user-facing)
			if len(args) < 2 {
				fmt.Fprintln(os.Stderr, "usage: rave-mate guardian <state-dir>")
				os.Exit(2)
			}
			sysexec.SetProcName("rmate-guardian")
			os.Exit(guardian.Run(args[1]))
		case "install", "uninstall", "status":
			os.Exit(runServiceCmd(args[0]))
		case "install-desktop", "uninstall-desktop":
			os.Exit(runDesktopCmd(args[0], args[1:]))
		case "ctl":
			os.Exit(runCtl(args[1:]))
		case "import":
			os.Exit(runImport(args[1:]))
		case "traktor-qml":
			os.Exit(runTraktorQML(args[1:]))
		case "traktor-map":
			os.Exit(runTraktorMap(args[1:]))
		case "rbxscan":
			os.Exit(runRbxScan(args[1:]))
		case "repair-collection":
			os.Exit(runRepairCollection(args[1:]))
		case "version", "--version", "-v":
			fmt.Println("rave-mate", version.String())
			os.Exit(0)
		}
	}

	headless := flag.Bool("headless", false, "run headless for an OS service manager (no tray/window)")
	svc := flag.Bool("service", false, "alias of --headless")
	takeover := flag.Bool("takeover", false, "windowed launch stops a running headless service and takes its slot (the service does not return on its own)")
	flag.Parse()
	app.SetTakeover(*takeover)

	err := app.Run(*headless || *svc)
	if exe := app.ReexecTarget(); exe != "" {
		reexec(exe)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "rave-mate:", err)
		os.Exit(1)
	}
}

// reexec replaces this process with the swapped (or rolled-back) binary after the app shut down
// cleanly. If exec itself fails, the new build is unusable: restore .prev, pin it bad, exec that.
func reexec(exe string) {
	err := selfupdate.Reexec(exe) // returns only on failure
	fmt.Fprintln(os.Stderr, "rave-mate: re-exec", exe, "failed:", err)
	if rerr := selfupdate.NewGuard(exe).RollbackNow(); rerr != nil {
		fmt.Fprintln(os.Stderr, "rave-mate: rollback:", rerr)
		os.Exit(1)
	}
	err = selfupdate.Reexec(exe)
	fmt.Fprintln(os.Stderr, "rave-mate: re-exec of restored build failed:", err)
	os.Exit(1)
}

// runRepairCollection repairs older rave-mate write damage in a Traktor collection.nml:
// pad slots renumbered into track-time order, stacked duplicate cues dropped, padded
// TYPE-4 anchors split into Traktor's native two-cue form, and (with -ref) phase-shifted
// grid markers restored onto a pre-damage backup's lattice. Backup-first; refuses while
// Traktor runs.
func runRepairCollection(args []string) int {
	fs := flag.NewFlagSet("repair-collection", flag.ExitOnError)
	ref := fs.String("ref", "", "reference collection.nml (pre-damage backup) for grid-phase restore")
	dry := fs.Bool("dry", false, "analyze and report only, write nothing")
	_ = fs.Parse(args)
	path := fs.Arg(0)
	if path == "" {
		installs, err := musiclib.DiscoverTraktor()
		if err != nil || len(installs) == 0 {
			fmt.Fprintln(os.Stderr, "no Traktor install found - pass the collection.nml path")
			return 1
		}
		for _, in := range installs {
			if in.Collection != "" {
				path = in.Collection
				break
			}
		}
		if path == "" {
			fmt.Fprintln(os.Stderr, "no collection.nml found - pass the path")
			return 1
		}
	}
	fmt.Println("collection:", path)
	opts := musiclib.RepairOptions{DryRun: *dry}
	if *ref != "" {
		f, err := os.Open(*ref)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ref:", err)
			return 1
		}
		grids, gerr := musiclib.ParseCollectionGrids(bufio.NewReaderSize(f, 1<<20))
		_ = f.Close()
		if gerr != nil {
			fmt.Fprintln(os.Stderr, "ref parse:", gerr)
			return 1
		}
		opts.Ref = grids
		fmt.Printf("reference: %s (%d single-grid entries)\n", *ref, len(grids))
	}
	if !*dry {
		if cuewriteback.TraktorRunning() {
			fmt.Fprintln(os.Stderr, "Traktor is running - close it first (it overwrites collection.nml from memory on save)")
			return 1
		}
		backupRoot, err := config.DataPath("library-backups")
		if err == nil {
			err = cuewriteback.BackupFile(backupRoot, "traktor-repair", path)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "backup failed (refusing to write):", err)
			return 1
		}
		fmt.Println("backed up to", backupRoot)
	}
	rep, err := musiclib.RepairCollectionFile(path, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair:", err)
		return 1
	}
	mode := "repaired"
	if *dry {
		mode = "would repair"
	}
	fmt.Printf("%d entries scanned; %s %d:\n", rep.Entries, mode, rep.Changed)
	fmt.Printf("  pads renumbered into time order: %d entries\n", rep.PadsReordered)
	fmt.Printf("  stacked duplicate cues dropped:  %d\n", rep.DupesRemoved)
	fmt.Printf("  padded grid cues split:          %d\n", rep.PadsSplit)
	fmt.Printf("  grid markers restored:           %d\n", rep.GridsRestored)
	for _, d := range rep.Details {
		fmt.Println("   ", d)
	}
	if len(rep.Details) == repairDetailCapNote(rep) {
		fmt.Println("    … (detail list capped)")
	}
	return 0
}

// repairDetailCapNote reports the cap when details were truncated (matches musiclib's cap).
func repairDetailCapNote(rep musiclib.RepairReport) int {
	if rep.Changed > len(rep.Details) {
		return len(rep.Details)
	}
	return -1
}

// runRbxScan hunts rekordbox.exe memory for pointer chains to a known loaded string (title/artist),
// printing candidate static chains to seed the per-version offsets (rekordboxsrc/memory_windows.go).
func runRbxScan(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, `usage: rave-mate rbxscan "<a track title/artist currently loaded on a deck>"`)
		return 2
	}
	if err := rekordboxsrc.RunScan(args[0]); err != nil {
		fmt.Fprintln(os.Stderr, "rbxscan:", err)
		return 1
	}
	return 0
}

// runImport scans an external DJ library into the app's model (local only): discovers the
// install, reads the collection, prints a summary. Traktor / Serato / VirtualDJ.
func runImport(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: rave-mate import <traktor|serato|virtualdj>")
		return 2
	}
	switch args[0] {
	case "traktor":
		return importTraktor()
	case "serato":
		return importSerato()
	case "virtualdj":
		return importVirtualDJ()
	default:
		fmt.Fprintln(os.Stderr, "usage: rave-mate import <traktor|serato|virtualdj>")
		return 2
	}
}

// importTraktor discovers every Traktor version, streams the newest collection, prints a summary.
func importTraktor() int {
	installs, err := musiclib.DiscoverTraktor()
	if err != nil || len(installs) == 0 {
		fmt.Fprintln(os.Stderr, "no Traktor install found under Documents/Native Instruments")
		return 1
	}
	for _, in := range installs {
		fmt.Printf("found Traktor %s - %s\n", in.Version, in.Dir)
	}
	in := installs[0]
	if in.Collection == "" {
		fmt.Fprintln(os.Stderr, "newest install has no collection.nml")
		return 1
	}
	f, err := os.Open(in.Collection)
	if err != nil {
		fmt.Fprintln(os.Stderr, "open collection:", err)
		return 1
	}
	defer func() { _ = f.Close() }()

	fmt.Printf("scanning %s …\n", in.Collection)
	genres := map[string]int{}
	missing := 0
	n, err := musiclib.ParseCollection(f, func(t musiclib.Track) {
		if t.Genre != "" {
			genres[t.Genre]++
		}
		if _, e := os.Stat(t.Path); e != nil {
			missing++
		}
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "parse:", err)
		return 1
	}
	fmt.Printf("\n%d tracks (%d files missing on disk) across %d genres\n", n, missing, len(genres))
	for _, g := range topN(genres, 8) {
		fmt.Printf("  %5d  %s\n", g.count, g.name)
	}
	if in.HistoryDir != "" {
		if ents, e := os.ReadDir(in.HistoryDir); e == nil {
			sessions := 0
			for _, en := range ents {
				if strings.HasSuffix(en.Name(), ".nml") {
					sessions++
				}
			}
			fmt.Printf("%d play-history sessions in %s\n", sessions, in.HistoryDir)
		}
	}
	return 0
}

// importSerato reads the Serato library (database V2 + crates) from the default _Serato_ dir
// (+ per-drive _Serato_ folders) and prints a summary.
func importSerato() int {
	dir, err := serato.DefaultDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "serato:", err)
		return 1
	}
	dirs := append([]string{dir}, serato.DrivesSeratoDirs()...)
	var tracks []serato.Track
	var crates int
	for _, d := range dirs {
		ts, cs, e := serato.LoadCollection(d)
		if e != nil {
			continue // a drive without a real _Serato_ db just contributes nothing
		}
		fmt.Printf("found %s - %d tracks, %d crates\n", d, len(ts), len(cs))
		tracks = append(tracks, ts...)
		crates += len(cs)
	}
	if len(tracks) == 0 {
		fmt.Fprintln(os.Stderr, "no Serato library found (is _Serato_/database V2 present?)")
		return 1
	}
	printLibrarySummary(len(tracks), countGenresMissing(tracks))
	fmt.Printf("%d crates\n", crates)
	return 0
}

// importVirtualDJ reads VirtualDJ's database.xml (Documents + per-drive) and prints a summary.
func importVirtualDJ() int {
	dir, err := virtualdj.DefaultDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "virtualdj:", err)
		return 1
	}
	files := virtualdj.DatabaseFiles(dir)
	if len(files) == 0 {
		fmt.Fprintln(os.Stderr, "no VirtualDJ database.xml found under", dir)
		return 1
	}
	for _, f := range files {
		fmt.Printf("found %s\n", f)
	}
	tracks, err := virtualdj.LoadCollection(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "parse:", err)
		return 1
	}
	gs := map[string]int{}
	missing := 0
	for _, t := range tracks {
		if t.Genre != "" {
			gs[t.Genre]++
		}
		if t.Path != "" {
			if _, e := os.Stat(t.Path); e != nil {
				missing++
			}
		}
	}
	printLibrarySummary(len(tracks), summary{genres: gs, missing: missing})
	return 0
}

// summary holds a collection's genre histogram + count of files missing on disk.
type summary struct {
	genres  map[string]int
	missing int
}

// countGenresMissing tallies genres + on-disk-missing for Serato tracks.
func countGenresMissing(tracks []serato.Track) summary {
	gs := map[string]int{}
	missing := 0
	for _, t := range tracks {
		if t.Genre != "" {
			gs[t.Genre]++
		}
		if t.Path != "" {
			if _, e := os.Stat(t.Path); e != nil {
				missing++
			}
		}
	}
	return summary{genres: gs, missing: missing}
}

// printLibrarySummary prints the shared "N tracks (M missing) across G genres" + top genres.
func printLibrarySummary(n int, s summary) {
	fmt.Printf("\n%d tracks (%d files missing on disk) across %d genres\n", n, s.missing, len(s.genres))
	for _, g := range topN(s.genres, 8) {
		fmt.Printf("  %5d  %s\n", g.count, g.name)
	}
}

type genreCount struct {
	name  string
	count int
}

func topN(m map[string]int, n int) []genreCount {
	gs := make([]genreCount, 0, len(m))
	for k, v := range m {
		gs = append(gs, genreCount{k, v})
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].count > gs[j].count })
	if len(gs) > n {
		gs = gs[:n]
	}
	return gs
}

// runTraktorQML installs/removes/inspects the Traktor api-client QML mod (the localhost:8080
// feed). apply/revert write under Program Files, so they self-elevate (UAC) when not already
// admin; the elevated child writes any error to --result for the caller to read.
func runTraktorQML(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: rave-mate traktor-qml <status|apply|revert> [--result <file>]")
		return 2
	}
	cmd := args[0]
	resultPath := ""
	for i := 1; i < len(args); i++ {
		if args[i] == "--result" && i+1 < len(args) {
			resultPath = args[i+1]
		}
	}

	in, ok, err := traktorqml.Newest()
	if err != nil {
		fmt.Fprintln(os.Stderr, "traktor-qml:", err)
		return 1
	}
	if !ok {
		fmt.Fprintln(os.Stderr, "no Traktor Pro install with a D2 QML folder found under Program Files")
		return 1
	}

	switch cmd {
	case "status":
		s := traktorqml.Probe(in)
		fmt.Printf("Traktor %s\n  D2:      %s\n  patched: %v\n  Api/:    %v\n  healthy: %v\n  backups: %v\n",
			in.Version, in.D2Dir, s.Patched, s.ApiPresent, s.Healthy, s.HasBackup)
		return 0
	case "apply", "revert":
		if !elevate.IsElevated() {
			code, eerr := elevate.RunSelfElevated(append([]string{"traktor-qml"}, args...))
			if eerr != nil {
				if errors.Is(eerr, elevate.ErrDeclined) {
					fmt.Fprintln(os.Stderr, "elevation declined")
					return 1
				}
				fmt.Fprintln(os.Stderr, "elevation failed:", eerr)
				return 1
			}
			return code
		}
		var werr error
		if cmd == "apply" {
			_, werr = traktorqml.Apply(in, nil)
		} else {
			werr = traktorqml.Revert(in, nil)
		}
		writeQMLResult(resultPath, werr)
		if werr != nil {
			fmt.Fprintln(os.Stderr, "traktor-qml "+cmd+":", werr)
			return 1
		}
		fmt.Println("traktor-qml", cmd, "ok")
		return 0
	default:
		fmt.Fprintln(os.Stderr, "unknown traktor-qml command:", cmd)
		return 2
	}
}

// writeQMLResult records the elevated child's outcome ("" = success) for the caller to read.
func writeQMLResult(path string, err error) {
	if path == "" {
		return
	}
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	_ = os.WriteFile(path, []byte(msg), 0o644)
}

// runTraktorMap inspects the Traktor Controller Manager (devices in the target Settings.tsi).
func runTraktorMap(args []string) int {
	if len(args) == 0 || args[0] != "status" {
		fmt.Fprintln(os.Stderr, "usage: rave-mate traktor-map status")
		return 2
	}
	m := traktormap.New(logbus.New(1))
	names, err := m.DeviceNames()
	if err != nil {
		fmt.Fprintln(os.Stderr, "traktor-map:", err)
		return 1
	}
	if len(names) == 0 {
		fmt.Println("no Controller Manager devices found (or no Settings.tsi)")
		return 0
	}
	fmt.Println("Controller Manager devices:")
	for _, n := range names {
		fmt.Printf("  - %s\n", n)
	}
	return 0
}

// remotePprofArgs resolves the local output path (name in the ctl caller's cwd) and splits the
// optional args: an all-digit token is seconds, any other token is the nodeID.
func remotePprofArgs(args []string, name string) (path string, seconds int, nodeID string, err error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", 0, "", err
	}
	for _, a := range args {
		if n, e := strconv.Atoi(a); e == nil {
			seconds = n
		} else {
			nodeID = a
		}
	}
	return filepath.Join(cwd, name), min(seconds, 60), nodeID, nil
}

// runCtl talks to a running instance over the control socket.
// uiReplyOK: a ctl UI command's reply is not the holder's "no window" gate (app uiCommand) nor a
// failed capture - those exit 1 so scripts notice.
func uiReplyOK(resp string) bool {
	return !strings.HasPrefix(resp, "error: ") && !strings.HasPrefix(resp, "failed: ")
}

func runCtl(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: rave-mate ctl <status|setcue-check < FILE|snapshot|logs|show|tab NAME|quit|\n"+
			"                       resize WxH|click LABEL|act ACT [VAL]|tap X Y|drag X Y [X2 Y2]|type TEXT|read LABEL|\n"+
			"                       set LABEL VALUE|screenshot PATH|screenshot-all DIR|screenshot-region PATH X Y W H|screenshot-vr PATH|\n"+
			"                       surface-test [on|off|card [WxH@fps]|stats|reset]|\n"+
			"                       gio-snapshot [WINDOWID]|gio-tap WINDOWID CONTROLID|\n"+
			"                       sync-library|library-sync-status|sync-media [BUDGET]|media-sync-status|\n"+
			"                       sync-playlists|playlist-sync-status|cleanup-missing [dry]|\n"+
			"                       dmx-status|stream-status|mocap-status|crew-status|perf|pprof-cpu [SECONDS]|pprof-heap|goroutines|\n"+
			"                       tc-status|tc-start|tc-stop|ablelink-status|ablelink-resync|\n"+
			"                       pw-nodes|peers|pair <nodeID|name|host:port>|pair-confirm <nodeID> yes|no|unpair <nodeID|name>|\n"+
			"                       media-sources|routes|route-start <peer> <source> [--transport udp|tcp|auto]|route-stop <peer> <source|all>|\n"+
			"                       route-cap <peer> <source> [--kbps N|none] [--fps N|none]|route-resume <peer> <source>|route-forget <peer> <source>|\n"+
			"                       ndi [status|on|off|fps N|auto]|route-ndi <peer> <source> [on|off]|\n"+
			"                       encoder-scan|remote-encoder-scan [NODEID]|\n"+
			"                       frame-shot OUT.PNG [GRABS] [X,Y,W,H] SENDER...|remote-frame-shot OUT.PNG [GRABS] [X,Y,W,H] [@NODEID] SENDER...|\n"+
			"                       testcard [start [WxH@fps]|stop|stats|reset]|remote-testcard [@NODEID] ...|\n"+
			"                       remote-update [NODEID]|remote-logs [FILTER]|remote-ls PATH [NODEID]|self-update|\n"+
			"                       remote-perf|remote-pprof-cpu [SECONDS] [NODEID]|remote-pprof-heap [NODEID]|remote-goroutines [NODEID]>")
		return 2
	}
	switch args[0] {
	case "setcue-check":
		if len(args) != 1 || app.CheckSetcue(os.Stdin, os.Stdout) != nil {
			fmt.Fprintln(os.Stderr, "ctl: Setcue check failed (provide v1 JSON on stdin to a running, updated local app)")
			return 1
		}
	case "show": // Linux: opens the window on THIS desktop session (attach), else raises it
		resp, err := app.ShowWindow()
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if resp != "ok" {
			return 1
		}
	case "status", "quit", "sync-library", "library-sync-status", "media-sync-status",
		"sync-playlists", "playlist-sync-status", "libsync-status", "libsync-list", "libsync-auto-status", "vrperf", "obs-sync-status", "list-peers", "gpu-selftest",
		"tc-status", "tc-start", "tc-stop", "ablelink-status", "ablelink-resync":
		resp, err := app.Send(map[string]string{
			"status": "STATUS", "quit": "QUIT",
			"sync-library": "SYNC-LIBRARY", "library-sync-status": "LIBRARY-SYNC-STATUS",
			"media-sync-status": "MEDIA-SYNC-STATUS",
			"sync-playlists":    "SYNC-PLAYLISTS", "playlist-sync-status": "PLAYLIST-SYNC-STATUS",
			"libsync-status": "LIBSYNC-STATUS", "libsync-list": "LIBSYNC-LIST",
			"libsync-auto-status": "LIBSYNC-AUTO-STATUS", "vrperf": "VRPERF", "obs-sync-status": "OBS-SYNC-STATUS", "list-peers": "LIST-PEERS",
			"gpu-selftest": "GPU-SELFTEST",
			"tc-status":    "TC-STATUS", "tc-start": "TC-START", "tc-stop": "TC-STOP",
			"ablelink-status": "ABLELINK-STATUS", "ablelink-resync": "ABLELINK-RESYNC",
		}[args[0]])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "pw-nodes": // discovered PipeWire video nodes + which are capturable (Linux sender; multi-line)
		resp, err := app.SendMulti("PW-NODES")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "peers": // discovered + remembered + connected peers (nodeID/name/addr/state[/SAS/initiator]; multi-line)
		resp, err := app.SendMulti("PEERS")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "pair": // initiate pairing with a discovered nodeID|name or a direct host:port; prints the SAS (bounded wait)
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl pair <nodeID|name|host:port>")
			return 2
		}
		// The daemon blocks up to ~8s waiting for the SAS; outlast it.
		resp, err := app.SendMultiTimeout("PAIR "+strings.Join(args[1:], " "), 15*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "pair-confirm": // the local human's SAS verdict (both ends must confirm; never auto-accepts)
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl pair-confirm <nodeID> <yes|no>")
			return 2
		}
		resp, err := app.Send("PAIR-CONFIRM " + args[1] + " " + args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "unpair": // forget a remembered peer + close any live link
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl unpair <nodeID|name>")
			return 2
		}
		resp, err := app.Send("UNPAIR " + args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "media-sources": // local advertised sources + remote source adverts per peer (multi-line)
		resp, err := app.SendMulti("MEDIA-SOURCES")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "routes": // active routes both directions: transport/codec/geometry/fps/bitrate + UDP stats + per-stage histograms (multi-line)
		resp, err := app.SendMulti("ROUTES")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "media-perf": // media-plane Go GC/scheduler pause distributions (STEP-0 hang evidence)
		resp, err := app.SendMulti("MEDIA-PERF")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "route-start": // receiving side: request a peer's source (<peer> <source name> [--transport udp|tcp|auto])
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl route-start <peer> <source name> [--transport udp|tcp|auto]")
			return 2
		}
		resp, err := app.Send("ROUTE-START " + args[1] + " " + strings.Join(args[2:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "route-cap": // receiving side: show/set a received source's per-source caps (<peer> <source> [--kbps N|none] [--fps N|none])
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl route-cap <peer> <source name> [--kbps N|none] [--fps N|none]")
			return 2
		}
		resp, err := app.Send("ROUTE-CAP " + args[1] + " " + strings.Join(args[2:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "ndi": // NDI output (republish received routes as NDI sources): status | on | off | fps N|auto (multi-line)
		resp, err := app.SendMulti(strings.TrimSpace("NDI " + strings.Join(args[1:], " ")))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "route-ndi": // receiving side: show/set a received route's NDI output (<peer> <source> [on|off])
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl route-ndi <peer> <source name> [on|off]")
			return 2
		}
		resp, err := app.Send("ROUTE-NDI " + args[1] + " " + strings.Join(args[2:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "route-resume", "route-forget": // receiving side: resume a paused / forget a remembered receive (<peer> <source>)
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl "+args[0]+" <peer> <source name>")
			return 2
		}
		resp, err := app.Send(strings.ToUpper(args[0]) + " " + args[1] + " " + strings.Join(args[2:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "route-stop": // receiving side: PAUSE a route by source name, or "all"; route-forget removes (<peer> <source name|all>)
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl route-stop <peer> <source name|all>")
			return 2
		}
		resp, err := app.Send("ROUTE-STOP " + args[1] + " " + strings.Join(args[2:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "dmx-status": // DMX plane: universes seen (pps, source IP) + grid sink state (multi-line)
		resp, err := app.SendMulti("DMX-STATUS")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "stream-status": // VRSL DMX-over-video stream: push target + encoder state (multi-line)
		resp, err := app.SendMulti("STREAM-STATUS")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "mocap-status": // mocap capture master: source + packets + active dancers (multi-line)
		resp, err := app.SendMulti("MOCAP-STATUS")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "crew-status": // capture-crew relay: role + session + frames + drops (multi-line)
		resp, err := app.SendMulti("CREW-STATUS")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "vrinput": // local VR input/binding diagnostic (multi-line - read to EOF)
		resp, err := app.SendMulti("VRINPUT")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "perf": // local perf-diagnosis report (multi-line; the daemon samples ~1s)
		resp, err := app.SendMulti("PERF")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "encoder-scan": // read-only: which encoders OBS/Parsec/GPU are using + the affinity plan preview
		resp, err := app.SendMulti("ENCODER-SCAN")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "pprof-cpu": // CPU-profile the daemon ([seconds], default 10, cap 60) → config-dir .pprof + top-15 summary
		secs := 10
		if len(args) > 1 {
			n, err := strconv.Atoi(args[1])
			if err != nil || n <= 0 {
				fmt.Fprintln(os.Stderr, "usage: rave-mate ctl pprof-cpu [seconds]")
				return 2
			}
			secs = min(n, 60)
		}
		// capture blocks for the window - read deadline must outlast it
		resp, err := app.SendMultiTimeout(fmt.Sprintf("PPROF-CPU %d", secs), time.Duration(secs)*time.Second+45*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "pprof-heap": // heap profile → config-dir .pprof + top allocation summary
		resp, err := app.SendMultiTimeout("PPROF-HEAP", 45*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "goroutines": // full goroutine dump (grouped stacks) inline - often enough to spot a hot loop
		resp, err := app.SendMulti("GOROUTINES")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-pprof-cpu": // a paired peer's CPU profile ([seconds] [nodeID]) → rave-mate_remote_cpu.pprof in CWD
		path, secs, nodeID, err := remotePprofArgs(args[1:], "rave-mate_remote_cpu.pprof")
		if err != nil {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl remote-pprof-cpu [seconds] [nodeID]")
			return 2
		}
		wire := "REMOTE-PPROF-CPU " + path
		if secs > 0 {
			wire += fmt.Sprintf(" %d", secs)
		} else {
			secs = 10
		}
		if nodeID != "" {
			wire += " " + nodeID
		}
		resp, err := app.SendMultiTimeout(wire, time.Duration(secs)*time.Second+60*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-pprof-heap": // a paired peer's heap profile ([nodeID]) → rave-mate_remote_heap.pprof in CWD
		path, _, nodeID, err := remotePprofArgs(args[1:], "rave-mate_remote_heap.pprof")
		if err != nil {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl remote-pprof-heap [nodeID]")
			return 2
		}
		wire := "REMOTE-PPROF-HEAP " + path
		if nodeID != "" {
			wire += " " + nodeID
		}
		resp, err := app.SendMultiTimeout(wire, 60*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-goroutines": // a paired peer's goroutine dump ([nodeID]), inline
		resp, err := app.SendMultiTimeout("REMOTE-GOROUTINES "+strings.Join(args[1:], " "), 30*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "sync-dj": // run a cross-DJ-software sync job by id; "dry" = preview only
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl sync-dj <jobID> [dry]")
			return 2
		}
		wire := "SYNC-DJ " + args[1]
		if len(args) > 2 && args[2] == "dry" {
			wire += " DRY"
		}
		resp, err := app.Send(wire)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "cleanup-missing": // remove missing-file tracks from DB + prune collection.nml; "dry" = report only
		wire := "CLEANUP-MISSING"
		if len(args) > 1 && args[1] == "dry" {
			wire = "CLEANUP-MISSING DRY"
		}
		resp, err := app.Send(wire)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "launch-group": // relaunch a crash-recovery app group by id
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl launch-group <groupID>")
			return 2
		}
		resp, err := app.Send("LAUNCH-GROUP " + args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "sync-media": // optional arg: waveform budget per run
		cmd := "SYNC-MEDIA"
		if len(args) > 1 {
			cmd += " " + args[1]
		}
		resp, err := app.Send(cmd)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "gio-snapshot": // Gio windows: no arg = list open windows; with ID = that window's control tree
		resp, err := app.SendMulti(strings.TrimSpace("GIO-SNAPSHOT " + strings.Join(args[1:], " ")))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "gio-tap": // synthesize a control activation in a Gio window
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl gio-tap <windowID> <controlID>")
			return 2
		}
		resp, err := app.Send("GIO-TAP " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "snapshot":
		resp, err := app.Snapshot()
		if err != nil && resp == "" {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Print(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "resize":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl resize <w>x<h>  (e.g. 400x800)")
			return 2
		}
		resp, err := app.Send("RESIZE " + args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "scroll": // scroll the main content pane (webview; verification aid)
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl scroll <y-px>")
			return 2
		}
		resp, err := app.Send("SCROLL " + args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "click":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl click <label substring>")
			return 2
		}
		resp, err := app.Send("CLICK " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "act": // post a raw UI action through the page act pipeline (webview renderer)
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, `usage: rave-mate ctl act <act> [val]  (act with spaces: quote it - act '"ce-open:C:\My Music\a.flac"' [val]; \" = literal quote, other backslashes verbatim)`)
			return 2
		}
		resp, err := app.Send("ACT " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "drag": // real pointer gesture: reaches [data-actpos] surfaces that tap's click() cannot
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl drag <x> <y> [<x2> <y2>]")
			return 2
		}
		dargs := args[1] + " " + args[2]
		if len(args) >= 5 {
			dargs += " " + args[3] + " " + args[4]
		}
		resp, err := app.Send("DRAG " + dargs)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "tap":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl tap <x> <y>")
			return 2
		}
		resp, err := app.Send("TAP " + args[1] + " " + args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "tap2":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl tap2 <x> <y>  (right-click)")
			return 2
		}
		resp, err := app.Send("TAP2 " + args[1] + " " + args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "type":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl type <text...>")
			return 2
		}
		resp, err := app.Send("TYPE " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "read":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl read <label substring>")
			return 2
		}
		resp, err := app.Send("READ " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "set":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl set <label substring> <value...>")
			return 2
		}
		// The server splits the first token as label, rest as value, so spaces in
		// either side round-trip correctly.
		resp, err := app.Send("SET " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "screenshot":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl screenshot <path.png>")
			return 2
		}
		resp, err := app.Send("SCREENSHOT " + args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "surface-test": // native render surface: the hole (P2) and the frame producer (P3)
		sub := "stats"
		if len(args) > 1 {
			sub = args[1]
		}
		switch sub {
		case "on", "off", "card", "stats", "reset":
		default:
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl surface-test [on|off|card [WxH@fps]|stats|reset]\n"+
				"  on    Injects a [data-surface] hole into the live page FROM THE WINDOW CHILD and opens a\n"+
				"        DirectComposition visual under it (solid colour). Proves the hole, the z-order (page\n"+
				"        content, modals and smart-select panels still draw ON TOP) and the rect tracking on\n"+
				"        scroll/resize.\n"+
				"  card  Also starts the P3 PRODUCER: a supervised `rave-mate worker surface` child renders\n"+
				"        internal/testcard into a shared D3D11 texture ring (keyed mutex, named after the\n"+
				"        surface id) and the window child presents it. No editor, no encode, no MSE. The\n"+
				"        producer renders at the size the SURFACE asks for, so the present is a 1:1 crop:\n"+
				"        scroll the surface half out of view and the picture is CROPPED, not squashed.\n"+
				"        WxH@fps only bounds the fallback used until the surface reports its rect.\n"+
				"  stats Samples what is ACTUALLY ON SCREEN - the child crops its own window to the surface -\n"+
				"        and judges it with internal/framedebug (did the picture MOVE) plus the testcard\n"+
				"        in-picture sequence (WHICH frame, how old, what froze). Rate counters answer neither;\n"+
				"        a 4K route once republished one identical frame for 48 min at \"fps 58.5\". Call it\n"+
				"        repeatedly - each call is one sample.\n"+
				"  reset Clears the sampler tallies (leaves the producer running).\n"+
				"  off   Removes the hole and stops the producer.\n"+
				"  Needs the zig window child under visual hosting (features.ui.shellHosting=\"visual\", the\n"+
				"  default). Leave it OFF when you are done.")
			return 2
		}
		// SendMulti, not Send: `stats` answers with the producer, the transport and BOTH oracles -
		// Send truncates at the first newline and the interesting lines are all after it.
		resp, err := app.SendMulti(strings.TrimSpace("SURFACE-TEST " + strings.Join(args[1:], " ")))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "screenshot-all": // sweep every tab (+scroll positions) → PNGs + report.txt (visual verification)
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl screenshot-all <dir>")
			return 2
		}
		// The sweep visits every tab + scroll positions - well past the 5s default deadline.
		resp, err := app.SendMultiTimeout("SCREENSHOT-ALL "+args[1], 5*time.Minute)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "screenshot-region":
		if len(args) < 6 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl screenshot-region <path.png> <x> <y> <w> <h>")
			return 2
		}
		resp, err := app.Send("SCREENSHOT-REGION " + args[1] + " " + strings.Join(args[2:6], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "screenshot-vr": // capture the SteamVR VR-View mirror window (opt-in: VROverlay.vrViewCapture)
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl screenshot-vr <path.png>")
			return 2
		}
		resp, err := app.Send("SCREENSHOT-VR " + args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-screenshot", "remote-screenshot-vr": // capture a paired peer's app window / VR-View to a local PNG
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl "+args[0]+" <path.png> [nodeID]")
			return 2
		}
		wire := "REMOTE-SHOT "
		if args[0] == "remote-screenshot-vr" {
			wire = "REMOTE-SHOT-VR "
		}
		wire += strings.Join(args[1:], " ")
		resp, err := app.Send(wire)
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-ls": // list a paired peer's directory (debug: inspect its files)
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl remote-ls <path> [nodeID]")
			return 2
		}
		resp, err := app.SendMulti("REMOTE-LS " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "frame-shot", "remote-frame-shot": // sample a video-share sender's CONTENT + dump the frame
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl "+args[0]+
				" <out.png> [grabs] [x,y,w,h] [@nodeID] <sender name...>\n"+
				"  no sender name -> lists the candidates\n"+
				"  crop is FULL resolution (x,y,w,h) - small in-frame text needs real pixels\n"+
				"  verdict: N grabs / M changed. 0 changed = the SOURCE is frozen, not the link.")
			return 2
		}
		wire := "FRAME-SHOT "
		if args[0] == "remote-frame-shot" {
			wire = "REMOTE-FRAME-SHOT "
		}
		resp, err := app.SendMulti(wire + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "testcard", "remote-testcard": // deterministic diagnostic Spout source + per-stage verdicts
		if len(args) >= 2 && args[1] == "help" {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl "+args[0]+" [@nodeID] [start [WxH@fps] | stop | stats | reset]\n"+
				"  start publishes Spout sender \"rave-mate testcard\" (default 1280x720@30); every frame\n"+
				"  carries its own seq+timestamp+session in-picture, so any stage with CPU pixels PROVES\n"+
				"  which frames were skipped (gaps), repeated (freezes) or delayed (drift).\n"+
				"  Bisect a chain: route the card DIRECTLY over a media route, then THROUGH OBS\n"+
				"  (Spout2 Capture source stretched to the canvas). Diff the two stats.\n"+
				"  stats (default) prints generator ground truth + every verifier stage; reset clears tallies.")
			return 2
		}
		wire := "TESTCARD"
		if args[0] == "remote-testcard" {
			wire = "REMOTE-TESTCARD"
		}
		resp, err := app.SendMulti(strings.TrimSpace(wire + " " + strings.Join(args[1:], " ")))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "self-update": // trigger the LOCAL instance's self-update+relaunch (socket cmd existed; CLI verb was missing)
		resp, err := app.Send("SELF-UPDATE")
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-update": // trigger a paired peer's self-update+relaunch (rave-mate app only; optional nodeID)
		resp, err := app.Send("REMOTE-UPDATE " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-vrinput": // a paired peer's VR input/binding diagnostic (optional nodeID; multi-line)
		resp, err := app.SendMulti("REMOTE-VRINPUT " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-perf": // a paired peer's perf-diagnosis report (optional nodeID; multi-line)
		resp, err := app.SendMulti("REMOTE-PERF " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-logs": // a paired peer's recent log tail ([nodeID] [filter-substring]; multi-line)
		resp, err := app.SendMulti("REMOTE-LOGS " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "remote-encoder-scan": // a paired peer's encoder-utilization scan + plan (optional nodeID; read-only, multi-line)
		resp, err := app.SendMulti("REMOTE-ENCODER-SCAN " + strings.Join(args[1:], " "))
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
	case "tab":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "usage: rave-mate ctl tab <name>")
			return 2
		}
		resp, err := app.Send("TAB " + args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
		fmt.Println(resp)
		if !uiReplyOK(resp) {
			return 1
		}
	case "logs":
		out := os.Stdout
		tailN := -1 // >=0 → non-following dump of the last N ring lines (`-n N`)
		rest := args[1:]
		for i := 0; i < len(rest); i++ {
			switch {
			case rest[i] == "--stderr":
				out = os.Stderr
			case rest[i] == "-n" && i+1 < len(rest):
				n, err := strconv.Atoi(rest[i+1])
				if err != nil {
					fmt.Fprintln(os.Stderr, "ctl: logs -n needs a number")
					return 2
				}
				tailN = n
				i++
			case strings.HasPrefix(rest[i], "-n"):
				n, err := strconv.Atoi(strings.TrimPrefix(rest[i], "-n"))
				if err != nil {
					fmt.Fprintln(os.Stderr, "ctl: logs -n needs a number")
					return 2
				}
				tailN = n
			}
		}
		if tailN >= 0 { // non-following ring dump
			if err := app.TailLogs(out, tailN); err != nil {
				fmt.Fprintln(os.Stderr, "ctl:", err)
				return 1
			}
			return 0
		}
		if err := app.StreamLogs(out); err != nil {
			fmt.Fprintln(os.Stderr, "ctl:", err)
			return 1
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown ctl command:", args[0])
		return 2
	}
	return 0
}

// runServiceCmd handles install/uninstall/status. install/uninstall on Windows need an
// elevated prompt (SCM); the unix paths are user-scoped.
func runServiceCmd(cmd string) int {
	switch cmd {
	case "install":
		if err := service.InstallInteractive(); err != nil {
			fmt.Fprintln(os.Stderr, "install:", err)
			return 1
		}
		fmt.Println("rave-mate service installed.")
	case "uninstall":
		if err := service.UninstallInteractive(); err != nil {
			fmt.Fprintln(os.Stderr, "uninstall:", err)
			return 1
		}
		fmt.Println("rave-mate service uninstalled.")
	case "status":
		st, err := service.Status()
		if err != nil {
			fmt.Fprintln(os.Stderr, "status:", err)
			return 1
		}
		fmt.Println("rave-mate service:", st)
		if line, err := app.Send("STATUS"); err == nil { // running daemon: build + update state
			fmt.Println(line)
		}
	}
	return 0
}

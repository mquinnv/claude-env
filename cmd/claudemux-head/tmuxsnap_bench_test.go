package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestPollExecBench compares the per-head tmux exec cost of the old poll (six
// tmux calls per head per tick) with sharedPoll, on a private tmux server with
// as many sessions as heads. Each simulated head is its own process, so the
// flock election is the real one. Skipped unless CLAUDEMUX_POLL_BENCH=1:
//
//	CLAUDEMUX_POLL_BENCH=1 CLAUDEMUX_POLL_BENCH_HEADS=21 CLAUDEMUX_POLL_BENCH_SECS=20 \
//	  go test -run '^TestPollExecBench$' -v -timeout 10m .
//
// The test counts its own execs; pair it with `sudo eslogger exec` to count
// them from outside, filtering on a parent whose executable is
// claudemux-head.test.
func TestPollExecBench(t *testing.T) {
	if os.Getenv("CLAUDEMUX_POLL_BENCH") != "1" {
		t.Skip("set CLAUDEMUX_POLL_BENCH=1 to run")
	}
	heads := benchEnvInt("CLAUDEMUX_POLL_BENCH_HEADS", 21)
	secs := benchEnvInt("CLAUDEMUX_POLL_BENCH_SECS", 20)

	sock := filepath.Join(t.TempDir(), "s")
	tm := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("tmux", append([]string{"-S", sock}, args...)...)
		cmd.Env = append(os.Environ(), "TMUX=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "s0", "-x", "120", "-y", "40", "sleep 3600")
	t.Cleanup(func() { exec.Command("tmux", "-S", sock, "kill-server").Run() })
	for i := 1; i < heads; i++ {
		tm("new-session", "-d", "-s", fmt.Sprintf("s%d", i), "sleep 3600")
	}
	var panes []string
	for i := 0; i < heads; i++ {
		s := fmt.Sprintf("s%d", i)
		tm("split-window", "-t", s, "sleep 3600") // the "claude" pane beside the head
		panes = append(panes, tm("display-message", "-p", "-t", s+":0.0", "#{pane_id}"))
	}
	serverPID := tm("display-message", "-p", "#{pid}")
	tmuxEnv := "TMUX=" + sock + "," + serverPID + ",0"

	for _, mode := range []string{"old", "new"} {
		snapDir := t.TempDir()
		cpu0 := benchCPUSeconds(t, serverPID)
		start := time.Now()
		fmt.Printf("BENCH %s start %s\n", mode, start.Format("15:04:05.000"))
		var wg sync.WaitGroup
		counts := make([]int, heads)
		for i, pane := range panes {
			wg.Add(1)
			go func(i int, pane string) {
				defer wg.Done()
				cmd := exec.Command(os.Args[0], "-test.run", "^TestPollBenchChild$")
				cmd.Env = append(os.Environ(), tmuxEnv, "TMUX_PANE="+pane,
					"CLAUDEMUX_POLL_BENCH_CHILD="+mode, "CLAUDEMUX_POLL_BENCH_DIR="+snapDir,
					"CLAUDEMUX_POLL_BENCH_SECS="+strconv.Itoa(secs))
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Errorf("child %s: %v\n%s", pane, err, out)
					return
				}
				for _, line := range strings.Split(string(out), "\n") {
					if n, ok := strings.CutPrefix(line, "EXECS "); ok {
						counts[i], _ = strconv.Atoi(strings.TrimSpace(n))
					}
				}
			}(i, pane)
		}
		wg.Wait()
		elapsed := time.Since(start).Seconds()
		total := 0
		for _, c := range counts {
			total += c
		}
		cpu := benchCPUSeconds(t, serverPID) - cpu0
		fmt.Printf("BENCH %s end %s heads=%d secs=%.1f tmux_execs=%d (%.1f/s) tmux_server_cpu=%.2fs (%.1f%%)\n",
			mode, time.Now().Format("15:04:05.000"), heads, elapsed, total, float64(total)/elapsed, cpu, 100*cpu/elapsed)
	}
}

// TestPollBenchChild is one simulated head: it polls once a second for the
// configured time and prints how many tmux execs it ran.
func TestPollBenchChild(t *testing.T) {
	mode := os.Getenv("CLAUDEMUX_POLL_BENCH_CHILD")
	if mode == "" {
		t.Skip("bench child only")
	}
	dir := os.Getenv("CLAUDEMUX_POLL_BENCH_DIR")
	snapshotDir = func() string { return dir }
	self := os.Getenv("TMUX_PANE")
	secs := benchEnvInt("CLAUDEMUX_POLL_BENCH_SECS", 20)

	execs := 0
	run := func(ctx context.Context, args ...string) string {
		execs++
		out, _ := exec.CommandContext(ctx, "tmux", args...).Output()
		return string(out)
	}
	runSnapshotTmux = func(ctx context.Context) (string, error) {
		execs++
		out, err := exec.CommandContext(ctx, "tmux", snapshotArgs()...).Output()
		return string(out), err
	}
	deadline := time.Now().Add(time.Duration(secs) * time.Second)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		switch mode {
		case "old":
			// The six calls the poll made before tmuxsnap.go, verbatim.
			execs++
			_ = listPanes(self)
			_ = run(ctx, "show-option", "-gqv", conductOption)
			_ = parseDeferMark(run(ctx, "display-message", "-p", "-t", self, deferMarkFormat()))
			name := strings.TrimSpace(run(ctx, "display-message", "-p", "-t", self, "#{session_name}"))
			_ = parseLineage(run(ctx, "list-sessions", "-F", lineageFormat), name)
			_ = parseFleet(run(ctx, "list-sessions", "-F", fleetFormat))
		case "new":
			if hp := sharedPoll(ctx, self); !hp.ok {
				t.Errorf("sharedPoll(%s) failed", self)
			}
		}
		cancel()
		<-tick.C
	}
	fmt.Printf("EXECS %d\n", execs)
}

func benchEnvInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}

// benchCPUSeconds is a process's accumulated CPU time, from ps.
func benchCPUSeconds(t *testing.T, pid string) float64 {
	t.Helper()
	out, err := exec.Command("ps", "-o", "time=", "-p", pid).Output()
	if err != nil {
		t.Fatalf("ps %s: %v", pid, err)
	}
	// [[dd-]hh:]mm:ss.ss
	var total float64
	for _, part := range strings.Split(strings.TrimSpace(string(out)), ":") {
		v, _ := strconv.ParseFloat(part, 64)
		total = total*60 + v
	}
	return total
}

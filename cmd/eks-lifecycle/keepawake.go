package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
)

// keepAwake stops a macOS laptop from idle/system-sleeping while a mutating
// run is in flight, by starting `caffeinate -is -w <our pid>` (it exits on
// its own when this process does). A run suspended by sleep leaves Terraform
// mid-apply with expiring credentials - exactly how the second eks-prod
// teardown on 2026-11-28 failed and left the cluster half torn down.
//
// Best effort: a no-op off macOS (e.g. CodeBuild) or if caffeinate is
// missing, and it does not prevent sleep when the lid is closed on battery.
func keepAwake() {
	if runtime.GOOS != "darwin" {
		return
	}
	path, err := exec.LookPath("caffeinate")
	if err != nil {
		return
	}
	cmd := exec.Command(path, "-is", "-w", strconv.Itoa(os.Getpid()))
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "warning: could not start caffeinate; keep this machine awake until the run finishes:", err)
		return
	}
	go func() { _ = cmd.Wait() }()
}

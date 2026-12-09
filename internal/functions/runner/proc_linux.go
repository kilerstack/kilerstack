//go:build linux

package runner

import (
	"fmt"
	"os"
	"syscall"
)

// sysProcAttr puts a worker in its own process group and kills it when the
// supervisor dies.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// readProc returns the CPU time (user + system, ms) and the resident memory of a process.
func readProc(pid int) (cpuMS, rssBytes uint64, ok bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	cpuMS, ok = parseStatCPU(b)
	if !ok {
		return 0, 0, false
	}
	if m, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid)); err == nil {
		var size, res uint64
		if _, err := fmt.Sscan(string(m), &size, &res); err == nil {
			rssBytes = res * uint64(os.Getpagesize())
		}
	}
	return cpuMS, rssBytes, true
}

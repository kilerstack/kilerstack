//go:build !linux

package runner

import "syscall"

// Outside Linux there is no /proc: the CPU and resident memory limits are off.
// The V8 heap limit and the wall clock limit still apply.
func sysProcAttr() *syscall.SysProcAttr { return nil }

func readProc(pid int) (cpuMS, rssBytes uint64, ok bool) { return 0, 0, false }

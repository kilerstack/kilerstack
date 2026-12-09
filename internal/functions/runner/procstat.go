package runner

import (
	"bytes"
	"strconv"
	"strings"
)

// clockTicksPerSecond is USER_HZ, 100 on every Linux build kilerstack targets.
const clockTicksPerSecond = 100

// parseStatCPU reads utime + stime (fields 14 and 15) of /proc/<pid>/stat.
// The command name (field 2) may contain spaces and parentheses, so the
// fields start after the last ")".
func parseStatCPU(b []byte) (ms uint64, ok bool) {
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(string(b[i+1:]))
	// f[0] is the state (field 3), so utime (field 14) is f[11] and stime is f[12].
	if len(f) < 13 {
		return 0, false
	}
	ut, err1 := strconv.ParseUint(f[11], 10, 64)
	st, err2 := strconv.ParseUint(f[12], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return (ut + st) * 1000 / clockTicksPerSecond, true
}

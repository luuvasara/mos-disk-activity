package activity

import (
	"strconv"
	"strings"
)

// IO reads /proc/diskstats (Documentation/admin-guide/iostats.rst): finished
// reads plus finished writes, by major:minor and by name. Reading it is a look
// at counters in memory; no disk is asked anything.
func IO(text string) map[string]uint64 {
	out := map[string]uint64{}
	for _, line := range strings.Split(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 {
			continue
		}
		r, err1 := strconv.ParseUint(f[3], 10, 64)
		w, err2 := strconv.ParseUint(f[7], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		out[f[0]+":"+f[1]] = r + w
		out[f[2]] = r + w
	}
	return out
}

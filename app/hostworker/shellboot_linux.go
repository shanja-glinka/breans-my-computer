//go:build linux

package hostworker

import (
	"bufio"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

var errNoBootTime = errors.New("boot time of the system is not known")

// bootTime returns when the system was started, from /proc/stat.
func bootTime() (time.Time, error) {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return time.Time{}, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "btime "); ok {
			sec, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			if err != nil {
				return time.Time{}, err
			}
			return time.Unix(sec, 0), nil
		}
	}
	return time.Time{}, errNoBootTime
}

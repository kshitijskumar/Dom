package platform

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// BootID returns the kernel's per-boot random id.
func BootID() (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// ProcessIdentity returns "<boot id>|<start time>" for a live process: two
// reads agree only for the same process, so a reused pid differs.
func ProcessIdentity(pid int) (string, error) {
	boot, err := BootID()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return "", err
	}
	start, err := parseStartTime(string(b))
	if err != nil {
		return "", err
	}
	return joinIdentity(boot, start), nil
}

// parseStartTime extracts field 22 (starttime) of /proc/<pid>/stat. The
// command name (field 2) may contain spaces and ')', so fields are counted
// after the last ')'.
func parseStartTime(stat string) (string, error) {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 {
		return "", fmt.Errorf("malformed stat %q", stat)
	}
	fields := strings.Fields(stat[i+1:])
	// fields[0] is field 3 (state), so field 22 is fields[19].
	if len(fields) < 20 {
		return "", fmt.Errorf("short stat %q", stat)
	}
	return fields[19], nil
}

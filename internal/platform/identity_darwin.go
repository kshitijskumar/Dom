package platform

import (
	"fmt"
	"strconv"

	"golang.org/x/sys/unix"
)

// BootID returns the per-boot session UUID.
func BootID() (string, error) {
	return unix.Sysctl("kern.bootsessionuuid")
}

// ProcessIdentity returns "<boot id>|<start time>" for a live process: two
// reads agree only for the same process, so a reused pid differs.
func ProcessIdentity(pid int) (string, error) {
	boot, err := BootID()
	if err != nil {
		return "", err
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return "", err
	}
	if int(kp.Proc.P_pid) != pid {
		return "", fmt.Errorf("process %d not found", pid)
	}
	st := kp.Proc.P_starttime
	return joinIdentity(boot, strconv.FormatInt(int64(st.Sec), 10)+"."+strconv.FormatInt(int64(st.Usec), 10)), nil
}

//go:build unix

package rescueid

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/unix"
)

func inspect(file Handle) (string, uint64, error) {
	var st unix.Stat_t
	err := unix.Fstat(int(file.Fd()), &st)
	runtime.KeepAlive(file)
	if err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("unix:%x:%x", st.Dev, st.Ino), uint64(st.Nlink), nil
}

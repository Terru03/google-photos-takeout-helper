//go:build windows

package rescueid

import (
	"fmt"
	"runtime"

	"golang.org/x/sys/windows"
)

func inspect(file Handle) (string, uint64, error) {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info)
	runtime.KeepAlive(file)
	if err != nil {
		return "", 0, err
	}
	return fmt.Sprintf("win:%x:%x:%x:%x:%x", info.VolumeSerialNumber,
		info.FileIndexHigh, info.FileIndexLow, info.CreationTime.HighDateTime, info.CreationTime.LowDateTime), uint64(info.NumberOfLinks), nil
}

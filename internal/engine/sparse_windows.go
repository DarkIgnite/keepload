//go:build windows

package engine

import (
	"os"
	"syscall"
)

const fsctlSetSparse = 0x000900c4

// makeSparse marks a new file as sparse. Without it, NTFS fills every byte
// before a write offset with zeros first, so the first write near the end of
// a 100 GB file would stall while 100 GB of zeros are written. Errors are
// ignored: file systems without sparse files (FAT32, exFAT) still work.
func makeSparse(f *os.File) {
	var n uint32
	_ = syscall.DeviceIoControl(syscall.Handle(f.Fd()), fsctlSetSparse, nil, 0, nil, 0, &n, nil)
}

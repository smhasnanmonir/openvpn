//go:build unix

package helper

import (
	"os"
	"syscall"
)

func stateDirOwnedByRoot(st os.FileInfo) bool {
	sys, ok := st.Sys().(*syscall.Stat_t)
	return ok && sys.Uid == 0
}

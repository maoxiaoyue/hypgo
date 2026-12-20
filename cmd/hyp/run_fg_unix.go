//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// inForegroundGroup 判斷 hyp run 是不是終端機的前景行程群組：是的話 Ctrl+C 的 SIGINT
// 已經由終端機送給群組裡的每個行程（包含應用程式）
func inForegroundGroup() bool {
	pgrp, err := unix.IoctlGetInt(int(os.Stdin.Fd()), unix.TIOCGPGRP)
	return err == nil && pgrp == unix.Getpgrp()
}

//go:build !windows && !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package main

// inForegroundGroup 這些平台無法判斷：一律轉送訊號
func inForegroundGroup() bool { return false }

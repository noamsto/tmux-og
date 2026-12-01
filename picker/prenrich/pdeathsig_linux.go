package main

import "syscall"

// Pdeathsig lets the watcher's forged child self-reap when the watcher dies
// uncatchably (SIGKILL).
func watchProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}

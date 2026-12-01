//go:build !linux

package main

import "syscall"

func watchProcAttr() *syscall.SysProcAttr {
	return nil
}

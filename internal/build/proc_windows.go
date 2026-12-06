//go:build windows

package build

import "syscall"

func sysProcAttr() *syscall.SysProcAttr { return nil }

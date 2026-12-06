//go:build !windows

package build

import "syscall"

// sysProcAttr puts the build process in its own process group so a timeout can
// terminate the whole tree (docker CLI plus any child) instead of orphaning it.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

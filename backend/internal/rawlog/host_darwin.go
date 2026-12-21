//go:build darwin

package rawlog

import "golang.org/x/sys/unix"

func hostOsLine() string {
	productVersion, _ := unix.Sysctl("kern.osproductversion")
	build, _ := unix.Sysctl("kern.osversion")
	kernel, _ := unix.Sysctl("kern.osrelease")
	return formatHostLine("macOS", "version", productVersion, "build", build, "kernel", kernel)
}

//go:build windows

package rawlog

import (
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	windowsCurrentVersionKey = `SOFTWARE\Microsoft\Windows NT\CurrentVersion`
)

func hostOsLine() string {
	var major, minor, build uint32
	if ver := windows.RtlGetVersion(); ver != nil {
		major, minor, build = ver.MajorVersion, ver.MinorVersion, ver.BuildNumber
	}

	var display string
	var ubr uint64
	var hasUbr bool
	if key, err := registry.OpenKey(registry.LOCAL_MACHINE, windowsCurrentVersionKey, registry.QUERY_VALUE); err == nil {
		defer key.Close()
		if val, _, err := key.GetStringValue("DisplayVersion"); err == nil && val != "" {
			display = val
		} else if val, _, err := key.GetStringValue("ReleaseId"); err == nil {
			display = val
		}
		if val, _, err := key.GetIntegerValue("UBR"); err == nil {
			ubr, hasUbr = val, true
		}
	}

	return formatHostLine("Windows",
		"version", formatWindowsVersion(major, minor, build, ubr, hasUbr),
		"display", display,
	)
}

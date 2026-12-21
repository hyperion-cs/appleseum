//go:build android

package rawlog

import "os"

func hostOsLine() string {
	return formatHostLine("Android", "termux", os.Getenv("TERMUX_VERSION"))
}

package rawlog

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"appleseum/backend/internal/product"
)

func TestParseOsRelease(t *testing.T) {
	cases := []struct {
		name string
		data string
		want string
	}{
		{
			name: "double quoted pretty name",
			data: "# comment\nNAME=\"Ubuntu\"\nPRETTY_NAME=\"Ubuntu 24.04.1 LTS\"\n",
			want: "Ubuntu 24.04.1 LTS",
		},
		{
			name: "single quoted pretty name",
			data: "PRETTY_NAME='Alpine Linux v3.21'\n",
			want: "Alpine Linux v3.21",
		},
		{
			name: "name and version id fallback",
			data: "NAME=Debian GNU/Linux\nVERSION_ID=\"12\"\n",
			want: "Debian GNU/Linux 12",
		},
		{
			name: "id fallback",
			data: "ID=alpine\nVERSION_ID=3.20\n",
			want: "alpine 3.20",
		},
		{
			name: "empty and malformed",
			data: "# comment\nno equals\n  \n",
			want: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseOsRelease([]byte(tc.data)); got != tc.want {
				t.Fatalf("parseOsRelease() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatHostLineAndWindowsVersion(t *testing.T) {
	if got := formatHostLine("macOS", "version", "15.3.1", "build", "", "kernel", "24.3.0"); got != `host os="macOS" version="15.3.1" kernel="24.3.0"` {
		t.Fatalf("formatHostLine() = %q", got)
	}
	if got := formatHostLine("  \t\r\n "); got != "" {
		t.Fatalf("formatHostLine(blank) = %q, want empty", got)
	}
	if got := formatWindowsVersion(10, 0, 26_100, 2_894, true); got != "10.0.26100.2894" {
		t.Fatalf("formatWindowsVersion(with ubr) = %q", got)
	}
	if got := formatWindowsVersion(10, 0, 19_045, 0, false); got != "10.0.19045" {
		t.Fatalf("formatWindowsVersion(no ubr) = %q", got)
	}
	if got := formatWindowsVersion(0, 0, 0, 0, false); got != "" {
		t.Fatalf("formatWindowsVersion(zero) = %q", got)
	}

	got := sanitizeHostValue("Linux\t\r\n" + strings.Repeat("я", maxHostFieldBytes))
	if strings.ContainsAny(got, "\r\n\t") || !utf8.ValidString(got) || !strings.HasSuffix(got, "...") || len(got) > maxHostFieldBytes+3 {
		t.Fatalf("sanitizeHostValue() = %q (len=%d)", got, len(got))
	}
}

func TestStartWritesVersionAndHostOsHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "debug.log")
	closeLog, err := Start(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := closeLog(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	wantVersion := fmt.Sprintf("raw logging started version=%q", product.ReleaseVersion())
	for _, want := range []string{wantVersion, "host os="} {
		if !strings.Contains(text, want) {
			t.Fatalf("missing %q in:\n%s", want, text)
		}
	}
}

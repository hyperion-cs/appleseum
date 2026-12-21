package product

import "testing"

func TestReleaseVersion(t *testing.T) {
	orig := Commit
	defer func() { Commit = orig }()

	if orig != "" {
		want := "v" + Version + " (" + orig + ")"
		if got := ReleaseVersion(); got != want {
			t.Fatalf("injected ReleaseVersion() = %q, want %q", got, want)
		}
	}

	cases := []struct {
		commit string
		want   string
	}{
		{commit: "", want: "v" + Version},
		{commit: "5857e08", want: "v" + Version + " (5857e08)"},
		{commit: "5857e08-x", want: "v" + Version + " (5857e08-x)"},
	}
	for _, tc := range cases {
		Commit = tc.commit
		if got := ReleaseVersion(); got != tc.want {
			t.Errorf("Commit=%q: ReleaseVersion() = %q, want %q", tc.commit, got, tc.want)
		}
	}
}

func TestUserAgent(t *testing.T) {
	if got, want := UserAgent(), "Appleseum v"+Version; got != want {
		t.Fatalf("UserAgent() = %q, want %q", got, want)
	}
	cases := []struct {
		in   string
		want string
	}{
		{"1.3.0", "Appleseum v1.3.0"},
		{"v1.3.0", "Appleseum v1.3.0"},
		{"", "Appleseum v" + Version},
		{"  ", "Appleseum v" + Version},
	}
	for _, tc := range cases {
		if got := UserAgentFor(tc.in); got != tc.want {
			t.Errorf("UserAgentFor(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

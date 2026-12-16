package housekeeping

import "testing"

func TestGoVersionFromGoMod(t *testing.T) {
	content := []byte(`module github.com/OpenSlides/openslides-cli

go 1.24

require (
	github.com/OpenSlides/openslides-go v0.0.0-20261211155739-41009a1cfe1e
	github.com/other/module v1.2.3 // indirect
)

require github.com/single/line v0.1.0
`)

	tests := []struct {
		module string
		want   string
		ok     bool
	}{
		{"github.com/OpenSlides/openslides-go", "v0.0.0-20261211155739-41009a1cfe1e", true},
		{"github.com/single/line", "v0.1.0", true},
		{"github.com/missing/module", "", false},
	}
	for _, tt := range tests {
		got, ok := GoVersionFromGoMod(content, tt.module)
		if got != tt.want || ok != tt.ok {
			t.Errorf("GoVersionFromGoMod(%q) = %q, %v; want %q, %v", tt.module, got, ok, tt.want, tt.ok)
		}
	}
}

func TestGoVersionFromGoModIgnoresComments(t *testing.T) {
	content := []byte("// github.com/commented/module v9.9.9\nrequire github.com/real/module v1.0.0\n")
	got, ok := GoVersionFromGoMod(content, "github.com/commented/module")
	if ok {
		t.Errorf("commented require should be ignored, got %q", got)
	}
}

func TestSHAFromVersion(t *testing.T) {
	tests := []struct {
		version string
		want    string
		ok      bool
	}{
		{"v0.0.0-20261211155739-41009a1cfe1e", "41009a1cfe1e", true},
		{"v1.2.3", "", false},
		{"41009a1cfe1e3d50a53b12aba86c7b59c8b1da01", "41009a1cfe1e3d50a53b12aba86c7b59c8b1da01", true},
		{"41009A1CFE1E", "41009a1cfe1e", true},
		{"", "", false},
		{"not-a-sha", "", false},
	}
	for _, tt := range tests {
		got, ok := SHAFromVersion(tt.version)
		if got != tt.want || ok != tt.ok {
			t.Errorf("SHAFromVersion(%q) = %q, %v; want %q, %v", tt.version, got, ok, tt.want, tt.ok)
		}
	}
}

func TestIsSHA(t *testing.T) {
	if !IsSHA("41009a1cfe1e") {
		t.Error("12 hex chars should be a SHA")
	}
	if !IsSHA("  41009a1cfe1e  ") {
		t.Error("surrounding whitespace should be trimmed")
	}
	if IsSHA("v0.0.0-20261211155739-41009a1cfe1e") {
		t.Error("pseudo versions are not SHAs")
	}
	if IsSHA("main") {
		t.Error("branch names are not SHAs")
	}
}

func TestSHAEquals(t *testing.T) {
	full := "41009a1cfe1e3d50a53b12aba86c7b59c8b1da01"
	tests := []struct {
		a, b string
		want bool
	}{
		{full, full, true},
		{"41009a1cfe1e", full, true},
		{full, "41009a1cfe1e", true},
		{"41009a1cfe1e", "41009a1cfe1e", true},
		{"41009A1CFE1E", full, true},
		{"753b5399afd5", full, false},
		{"", full, false},
		{full, "", false},
	}
	for _, tt := range tests {
		if got := SHAEquals(tt.a, tt.b); got != tt.want {
			t.Errorf("SHAEquals(%q, %q) = %v; want %v", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestShortSHA(t *testing.T) {
	if got := ShortSHA("41009a1cfe1e3d50a53b12aba86c7b59c8b1da01"); got != "41009a1cfe1e" {
		t.Errorf("ShortSHA = %q", got)
	}
	if got := ShortSHA("41009a1c"); got != "41009a1c" {
		t.Errorf("ShortSHA short input = %q", got)
	}
}

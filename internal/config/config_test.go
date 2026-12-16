package config

import "testing"

func TestIsBranchSelected(t *testing.T) {
	cfg := Default()
	tests := []struct {
		branch string
		want   bool
	}{
		{"main", true},
		{"feature/keycloak", true},
		{"stable/4.3.x", true},
		{"staging/4.3.10", true},
		{"transitional/legacy", false},
		{"featurex/thing", false}, // no "/" separator: prefix must be a path component
		{"mainline", false},
	}
	for _, tt := range tests {
		if got := cfg.IsBranchSelected(tt.branch); got != tt.want {
			t.Errorf("IsBranchSelected(%q) = %v; want %v", tt.branch, got, tt.want)
		}
	}

	all := Default()
	all.BranchPatterns = []string{"all"}
	if !all.IsBranchSelected("whatever") {
		t.Error(`pattern "all" should select every branch`)
	}
}

func TestIsUpdatePR(t *testing.T) {
	cfg := Default()
	tests := []struct {
		login, head, title string
		want               bool
	}{
		{"openslides-automation[bot]", "dep/update-go-main", "Update openslides-go (main)", true},
		{"someone", "dep/update-meta-staging/4.3.10", "random title", true},
		{"someone", "dep/update-go-meta-main", "random title", true},
		{"someone", "dep/update-go-meta-feature/vote", "Update openslides-go and meta repository (feature/vote)", true},
		{"someone", "feature/thing", "Update meta repository (main)", true},
		{"someone", "feature/thing", "fix: something", false},
		{"openslides-automation[bot]", "feature/thing", " unrelated", true}, // bot author always counts
	}
	for _, tt := range tests {
		if got := cfg.IsUpdatePR(tt.login, tt.head, tt.title); got != tt.want {
			t.Errorf("IsUpdatePR(%q, %q, %q) = %v; want %v", tt.login, tt.head, tt.title, got, tt.want)
		}
	}
}

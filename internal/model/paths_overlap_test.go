package model

import "testing"

func TestPathsOverlap(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"internal/handlers/email.go", "internal/handlers/email.go", true},
		{"./internal/handlers/email.go", "internal\\handlers\\email.go", true},
		{"internal/handlers", "internal/handlers/email.go", true},
		{"internal/handlers/", "internal/handlers/email.go", true},
		{"internal/handlers/*", "internal/handlers/email.go", true},
		{"internal/handlers/**", "internal/handlers/sub/email.go", true},
		{"internal/handlers/email.go", "internal/handlers/ticket.go", false},
		{"internal/api", "internal/apiv2/routes.go", false},
		{"", "internal/handlers/email.go", false},
		{".", "internal/handlers/email.go", false},
		{"*", "internal/handlers/email.go", false},
	}
	for _, tc := range cases {
		if got := PathsOverlap(tc.a, tc.b); got != tc.want {
			t.Errorf("PathsOverlap(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
		if got := PathsOverlap(tc.b, tc.a); got != tc.want {
			t.Errorf("PathsOverlap(%q, %q) = %v, want %v (symmetric)", tc.b, tc.a, got, tc.want)
		}
	}
}

func TestFilesOverlap(t *testing.T) {
	if FilesOverlap(nil, []string{"a.go"}) {
		t.Fatal("empty slice must not overlap")
	}
	if FilesOverlap([]string{"a.go"}, nil) {
		t.Fatal("empty slice must not overlap")
	}
	if !FilesOverlap([]string{"router.go", "pkg/a.go"}, []string{"pkg/b.go", "./router.go"}) {
		t.Fatal("expected overlap on router.go")
	}
	if FilesOverlap([]string{"pkg/a.go"}, []string{"pkg/b.go"}) {
		t.Fatal("expected no overlap between sibling files")
	}
}

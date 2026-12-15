package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kshitijskumar/dom/internal/provider"
)

func TestDisplayPath(t *testing.T) {
	root := t.TempDir()
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(real, "work")
	if err := os.MkdirAll(filepath.Join(cwd, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(real, "link")
	if err := os.Symlink(cwd, link); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, in, want string }{
		{"inside", filepath.Join(cwd, "sub", "a.go"), filepath.Join("sub", "a.go")},
		{"outside", "/etc/passwd", "passwd"},
		{"dotdot", "../x/y.go", "y.go"},
		{"relative", "sub/a.go", filepath.Join("sub", "a.go")},
		{"via symlinked cwd", filepath.Join(link, "sub", "a.go"), filepath.Join("sub", "a.go")},
		{"missing file under symlinked cwd", filepath.Join(link, "sub", "gone.go"), filepath.Join("sub", "gone.go")},
		{"empty", "", ""},
	}
	for _, tc := range cases {
		if got := displayPath(tc.in, cwd); got != tc.want {
			t.Errorf("%s: displayPath(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
}

func TestShortCommand(t *testing.T) {
	cases := []struct{ in, want string }{
		{"cd x && go test ./... -run Foo", "go test ./..."},
		{"cd a; cd b && make test", "make test"},
		{"go   vet\n./...", "go vet ./..."},
		{"go test && echo done", "go test"},
		{"ls; pwd", "ls"},
		{"ls", "ls"},
		{"cd /tmp", ""},
		{"", ""},
		{strings.Repeat("é", 50), strings.Repeat("é", 40)},
	}
	for _, tc := range cases {
		if got := shortCommand(tc.in); got != tc.want {
			t.Errorf("shortCommand(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSanitizeByKind(t *testing.T) {
	cwd := "/w"
	if got := sanitize(provider.Activity{Kind: provider.ActivitySubagent, Target: "Review\n  the   code"}, cwd).Target; got != "Review the code" {
		t.Errorf("label = %q", got)
	}
	long := strings.Repeat("ü", 60)
	if got := sanitize(provider.Activity{Kind: provider.ActivitySubagent, Target: long}, cwd).Target; got != strings.Repeat("ü", 40) {
		t.Errorf("long label = %q", got)
	}
	if got := sanitize(provider.Activity{Kind: provider.ActivityTool, Tool: "x", Target: "secret"}, cwd).Target; got != "" {
		t.Errorf("tool target kept: %q", got)
	}
	a := sanitize(provider.Activity{Kind: provider.ActivityEdit, Tool: "Edit", Target: "/w/a/b.go", Failed: true}, cwd)
	if a.Target != filepath.Join("a", "b.go") || !a.Failed || a.Tool != "Edit" {
		t.Errorf("edit = %+v", a)
	}
}

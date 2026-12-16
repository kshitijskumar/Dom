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
	if a, ok := sanitize(provider.Activity{Kind: provider.ActivitySubagent, Target: "Review\n  the   code"}, cwd); !ok || a.Target != "Review the code" {
		t.Errorf("label = %+v, ok=%v", a, ok)
	}
	long := strings.Repeat("ü", 60)
	if a, ok := sanitize(provider.Activity{Kind: provider.ActivitySubagent, Target: long}, cwd); !ok || a.Target != strings.Repeat("ü", 40) {
		t.Errorf("long label = %+v, ok=%v", a, ok)
	}
	if a, ok := sanitize(provider.Activity{Kind: provider.ActivityTool, Tool: "x", Target: "secret"}, cwd); !ok || a.Target != "" {
		t.Errorf("tool target kept: %+v, ok=%v", a, ok)
	}
	a, ok := sanitize(provider.Activity{Kind: provider.ActivityEdit, Tool: "Edit", Target: "/w/a/b.go", Failed: true}, cwd)
	if !ok || a.Target != filepath.Join("a", "b.go") || !a.Failed || a.Tool != "Edit" {
		t.Errorf("edit = %+v, ok=%v", a, ok)
	}
}

func TestSanitizeMessage(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		want   string
		wantOK bool
	}{
		{
			name:   "normal prose",
			in:     "Standards reviewer finished with no findings.",
			want:   "Standards reviewer finished with no findings.",
			wantOK: true,
		},
		{
			name:   "multiline whitespace collapse",
			in:     "First line.\n\n   Second\tline\r\nThird   line.",
			want:   "First line. Second line Third line.",
			wantOK: true,
		},
		{
			name:   "markdown links",
			in:     "Recorded Round 1 in [ledger.md](file:///data/workspace/dom/.workflow-runs/issue-9/reviews/ledger.md) and checked [docs](https://example.com/path).",
			want:   "Recorded Round 1 in ledger.md and checked docs.",
			wantOK: true,
		},
		{
			name:   "leading backtick fence",
			in:     "```go\nfunc foo() {}\n```\n\nRefactoring the parser state machine.",
			want:   "Refactoring the parser state machine.",
			wantOK: true,
		},
		{
			name:   "multiple leading fences including tilde",
			in:     "\n~~~sh\necho hi\n~~~\n\n````markdown\n# title\n````\nDone with setup.",
			want:   "Done with setup.",
			wantOK: true,
		},
		{
			name:   "long ascii trims trailing space before ellipsis",
			in:     strings.Repeat("word ", 35),
			want:   strings.TrimRight(strings.Repeat("word ", 35)[:139], " ") + "…",
			wantOK: true,
		},
		{
			name:   "long multibyte runes",
			in:     strings.Repeat("ä", 150),
			want:   strings.Repeat("ä", 139) + "…",
			wantOK: true,
		},
		{
			name:   "inline triple backticks treated as prose",
			in:     "```dom wait``` now shows milestones.\nNext I'll update the tests.",
			want:   "```dom wait``` now shows milestones. Next I'll update the tests.",
			wantOK: true,
		},
		{
			name:   "indented 4 spaces not treated as fence",
			in:     "    ```\n    code\nprose after",
			want:   "``` code prose after",
			wantOK: true,
		},
		{
			name:   "blank",
			in:     "",
			wantOK: false,
		},
		{
			name:   "whitespace only",
			in:     "  \n\t\r\n ",
			wantOK: false,
		},
		{
			name:   "code only closed",
			in:     "```go\nfunc main() {}\n```\n",
			wantOK: false,
		},
		{
			name:   "code only unclosed",
			in:     "```go\nfunc main() {}",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := sanitize(provider.Activity{Kind: provider.ActivityMessage, Target: tc.in}, "/w")
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v (got=%+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.Target != tc.want {
				t.Errorf("Target = %q, want %q", got.Target, tc.want)
			}
			if r := []rune(got.Target); len(r) > maxMessageRunes {
				t.Errorf("len(runes) = %d > %d", len(r), maxMessageRunes)
			}
		})
	}
}

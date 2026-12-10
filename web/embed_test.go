package web

import (
	"io/fs"
	"path"
	"regexp"
	"strings"
	"testing"
)

var (
	importRe = regexp.MustCompile(`(?m)(?:^|[;\s])(?:import|export)\s[^'"]*?from\s*['"]([^'"]+)['"]|import\s*\(\s*['"]([^'"]+)['"]`)
	attrRe   = regexp.MustCompile(`(?:href|src)="([^"]+)"`)
)

// TestReferences checks that every module import and every file named by
// index.html or the manifest is embedded, so a missing file fails the
// build instead of the browser.
func TestReferences(t *testing.T) {
	f := FS()
	check := func(from, ref string) {
		if strings.Contains(ref, "://") || strings.HasPrefix(ref, "#") || strings.HasPrefix(ref, "data:") {
			return
		}
		if !strings.HasPrefix(ref, ".") && from != "index.html" && from != "manifest.json" {
			t.Errorf("%s: bare import %q (only relative imports work without a bundler)", from, ref)
			return
		}
		p := path.Clean(path.Join(path.Dir(from), ref))
		if _, err := fs.Stat(f, p); err != nil {
			t.Errorf("%s: %q is not embedded", from, ref)
		}
	}
	idx, err := fs.ReadFile(f, "index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range attrRe.FindAllStringSubmatch(string(idx), -1) {
		check("index.html", m[1])
	}
	if strings.Contains(string(idx), "<script>") || regexp.MustCompile(`<script(?:\s[^>]*)?>[^<]+</script>`).Match(idx) {
		t.Error("index.html has an inline script; the CSP only allows script files")
	}
	man, err := fs.ReadFile(f, "manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range regexp.MustCompile(`"src":\s*"([^"]+)"`).FindAllStringSubmatch(string(man), -1) {
		check("manifest.json", m[1])
	}
	n := 0
	err = fs.WalkDir(f, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".js") {
			return err
		}
		n++
		src, err := fs.ReadFile(f, p)
		if err != nil {
			return err
		}
		for _, m := range importRe.FindAllStringSubmatch(string(src), -1) {
			ref := m[1]
			if ref == "" {
				ref = m[2]
			}
			check(p, ref)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n < 10 {
		t.Errorf("only %d JavaScript files embedded", n)
	}
}

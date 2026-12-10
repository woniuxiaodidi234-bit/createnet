// Command linesh writes the line.sh of a GitHub release (docs/07 section
// 3). scripts/build-release.sh runs it after building the probes:
//
//	go run ./scripts/linesh -repo owner/name -tag v0.1.0 -dist dist -o dist/line.sh
//
// The script downloads nettest-probe-linux-<arch> of that release and
// checks it against the SHA-256 of the files in -dist.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/woniuxiaodidi234-bit/nettest/internal/line"
)

func main() {
	repo := flag.String("repo", "", "GitHub repository owner/name of the release")
	tag := flag.String("tag", "", "release tag, e.g. v0.1.0")
	dist := flag.String("dist", "dist", "directory with the nettest-probe-linux-* builds")
	out := flag.String("o", "", "output file (default: standard output)")
	flag.Parse()
	if err := run(*repo, *tag, *dist, *out); err != nil {
		fmt.Fprintln(os.Stderr, "linesh:", err)
		os.Exit(1)
	}
}

func run(repo, tag, dist, out string) error {
	sums := map[string]string{}
	for _, a := range line.LauncherArchs {
		s, err := fileSum(filepath.Join(dist, "nettest-probe-linux-"+a))
		if err != nil {
			return err
		}
		sums[a] = s
	}
	script, err := line.Launcher{Repo: repo, Tag: tag, Sums: sums}.Script()
	if err != nil {
		return err
	}
	if out == "" {
		_, err = io.WriteString(os.Stdout, script)
		return err
	}
	return os.WriteFile(out, []byte(script), 0o644)
}

func fileSum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

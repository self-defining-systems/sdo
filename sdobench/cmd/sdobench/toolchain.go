package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Faults that build a patched image run the app's tests with `go`, and pack
// scripts may build too. Whatever PATH the caller has (a non-interactive ssh
// shell often finds an older system go first, which rejects this repo's
// go.mod), put the toolchain sdobench itself was built with first, when it is
// still installed.
func init() { preferOwnGo() }

func preferOwnGo() {
	root := runtime.GOROOT() //nolint:staticcheck // the build toolchain, when it is still there
	if root == "" {
		return
	}
	bin := filepath.Join(root, "bin")
	if _, err := os.Stat(filepath.Join(bin, "go")); err != nil {
		return
	}
	path := os.Getenv("PATH")
	if strings.HasPrefix(path, bin+string(os.PathListSeparator)) || path == bin {
		return
	}
	os.Setenv("PATH", bin+string(os.PathListSeparator)+path)
}

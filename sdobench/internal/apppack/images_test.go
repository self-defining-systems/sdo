package apppack

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var imageLine = regexp.MustCompile(`(?m)^\s*-?\s*image:\s*"?([^\s"]+)"?\s*$`)

// A pack's manifests name every image by a tag that names its content (or a digest): a mutable tag (none, latest, dev)
// lets two hosts run different builds under one name, as sdobench/hotel:dev did.
func TestPackManifestImagesAreNotMutable(t *testing.T) {
	files, _ := filepath.Glob("../../examples/*/manifests/*.yaml")
	if len(files) == 0 {
		t.Fatal("no pack manifests found")
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range imageLine.FindAllStringSubmatch(string(b), -1) {
			img := m[1]
			if strings.Contains(img, "@sha256:") {
				continue
			}
			tag := ""
			if i := strings.LastIndex(img, ":"); i > strings.LastIndex(img, "/") {
				tag = img[i+1:]
			}
			switch tag {
			case "", "latest", "dev", "main", "master":
				t.Errorf("%s: image %s has a mutable tag: name its content (a version, a commit, a digest)", f, img)
			}
		}
	}
}

// The hotel app image is built locally: its tag comes from the pinned upstream commit and Dockerfile hash, and the
// manifests, up.sh and the targets snapshot deploy exactly what images.sh builds (--list builds nothing).
func TestHotelPackDeploysTheContentTagItBuilds(t *testing.T) {
	list := func(env ...string) []string {
		cmd := exec.Command("bash", filepath.Join(hotelPack, "images.sh"), "--list")
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("images.sh --list: %v", err)
		}
		return strings.Fields(string(out))
	}
	imgs := list("HOTEL_SRC=", "HOTEL_IMAGE=")
	app := imgs[0]
	if !regexp.MustCompile(`^sdobench/hotel:dsb-[0-9a-f]{12}-[0-9a-f]{8}$`).MatchString(app) {
		t.Fatalf("app image %q is not a content tag", app)
	}
	for _, f := range []string{"manifests/10-services.yaml", "manifests/20-frontend.yaml", "up.sh", "targets.json"} {
		b, err := os.ReadFile(filepath.Join(hotelPack, f))
		if err != nil {
			t.Fatal(err)
		}
		for _, ref := range regexp.MustCompile(`sdobench/hotel:[A-Za-z0-9._-]+`).FindAllString(string(b), -1) {
			if ref != app {
				t.Errorf("%s names %s, images.sh builds %s", f, ref, app)
			}
		}
	}

	// A source of one's own is tagged by its content: another file content, another tag.
	src := t.TempDir()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(src, "Dockerfile"), []byte("FROM scratch\n"), 0o644))
	a := list("HOTEL_SRC="+src, "HOTEL_IMAGE=")[0]
	must(os.WriteFile(filepath.Join(src, "main.go"), []byte("package main\n"), 0o644))
	b := list("HOTEL_SRC="+src, "HOTEL_IMAGE=")[0]
	if !strings.HasPrefix(a, "sdobench/hotel:src-") || a == b || a == app {
		t.Fatalf("HOTEL_SRC tags %q then %q (pinned %q): want src-<content hash>, different for different content", a, b, app)
	}
}

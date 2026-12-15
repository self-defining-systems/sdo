package onboard

import (
	"bufio"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/self-defining-systems/sdo/sdobench/internal/apppack"
	"github.com/self-defining-systems/sdo/sdobench/internal/journey"
	"github.com/self-defining-systems/sdo/sdobench/internal/template"
)

var (
	todoRE      = regexp.MustCompile(`\bTODO\b(\(\))?`)
	nodePortRE  = regexp.MustCompile(`^\s*-?\s*nodePort:\s*\d+`)
	namespaceRE = regexp.MustCompile(`^\s*namespace:\s*["']?([A-Za-z0-9][-A-Za-z0-9]*)["']?\s*(#.*)?$`)
	kubectlRE   = regexp.MustCompile(`\bkubectl\b`)
	// A readback of a list (a page, the newest N) loses sight of older writes.
	boundedRE = regexp.MustCompile(`[?&](limit|size|stop|count|page|per_page|pageSize|top)=`)
)

// CheckPack checks a pack directory without a cluster: app.yaml loads, the
// scripts are executable and use KUBE_CONTEXT, manifests leave the namespace
// and nodePort to sdobench and Kubernetes, the journeys parse and can see lost
// writes, the README and NOTICE exist, no TODO is left, and every
// app-specific fault entry loads and lints clean.
func CheckPack(dir string) []Finding {
	var fs findings
	p, err := apppack.Load(dir)
	if err != nil {
		fs.add(Error, "app.yaml", "%v", err)
		return fs
	}
	// What runs must be finished; the README is filled in as onboarding goes
	// (screening and faults come last), so a TODO there is only a warning.
	for _, f := range []string{"app.yaml", "journeys.yaml", "up.sh", "down.sh", "images.sh", "NOTICE"} {
		todos(&fs, Error, filepath.Join(p.Dir, f), f)
	}
	todos(&fs, Warn, filepath.Join(p.Dir, "README.md"), "README.md")
	for _, f := range []string{"README.md", "NOTICE"} {
		if _, err := os.Stat(filepath.Join(p.Dir, f)); err != nil {
			fs.add(Warn, f, "missing: say where the app comes from, its license and pinned version, and that nothing upstream is vendored")
		}
	}
	for _, s := range []struct{ what, path string }{{"up", p.Up}, {"down", p.Down}, {"images", p.Images}} {
		if s.path == "" {
			continue
		}
		rel, _ := filepath.Rel(p.Dir, s.path)
		st, err := os.Stat(s.path)
		if err != nil {
			fs.add(Error, rel, "%v", err)
			continue
		}
		if st.Mode()&0o111 == 0 {
			fs.add(Error, rel, "not executable (chmod +x)")
		}
		b, _ := os.ReadFile(s.path)
		if kubectlRE.Match(b) && !strings.Contains(string(b), "KUBE_CONTEXT") {
			fs.add(Error, rel, "calls kubectl without KUBE_CONTEXT: the current context may be another cluster")
		}
	}
	checkManifests(&fs, p.Dir)
	checkJourneys(&fs, p)
	if err := template.LoadPack(p.Dir, p.Name); err != nil {
		fs.add(Error, "faults", "%v", err)
		return fs
	}
	for _, en := range template.All() {
		if en.App == p.Name && en.Dir == filepath.Join(p.Dir, "faults") {
			fs = append(fs, LintEntry(en, nil)...)
		}
	}
	return fs
}

func todos(fs *findings, level, path, rel string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		if hasTODO(sc.Text()) {
			fs.add(level, rel, "line %d: TODO left: %s", n, strings.TrimSpace(sc.Text()))
		}
	}
}

// checkManifests looks at every YAML and JSON file of the pack that is not
// app.yaml, a journeys file or a fault entry.
func checkManifests(fs *findings, dir string) {
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if rel == "faults" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := filepath.Ext(path)
		base := filepath.Base(path)
		if (ext != ".yaml" && ext != ".yml" && ext != ".json") || strings.HasPrefix(base, "app.") || strings.HasPrefix(base, "journeys.") {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for n := 1; sc.Scan(); n++ {
			line := sc.Text()
			if nodePortRE.MatchString(line) {
				fs.add(Error, rel, "line %d: fixed nodePort: parallel namespaces would collide; let Kubernetes pick it", n)
			}
			if m := namespaceRE.FindStringSubmatch(line); m != nil && m[1] != "kube-system" {
				fs.add(Error, rel, "line %d: namespace %q in a manifest: up.sh applies with -n $NAMESPACE", n, m[1])
			}
		}
		return nil
	})
}

func checkJourneys(fs *findings, p *apppack.Pack) {
	rel, _ := filepath.Rel(p.Dir, p.JourneysPath)
	spec, err := journey.LoadSpec(p.JourneysPath)
	if err != nil {
		fs.add(Error, rel, "journeys: %v", err)
		return
	}
	writes := 0
	for _, j := range spec.Journeys {
		if !j.Write || j.Readback == nil {
			continue
		}
		writes++
		if boundedRE.MatchString(j.Readback.Request.Path) && j.Readback.Within == "" {
			fs.add(Warn, rel, "journey %s: the readback reads a bounded view (%s); read by ID, or say how long it shows a write with within", j.Name, j.Readback.Request.Path)
		}
	}
	if writes == 0 {
		fs.add(Warn, rel, "no write journey with a readback: lost or corrupted writes cannot be seen")
	}
}

// hasTODO finds a TODO marker; a Go context.TODO() call is not one.
func hasTODO(s string) bool {
	for _, m := range todoRE.FindAllString(s, -1) {
		if m == "TODO" {
			return true
		}
	}
	return false
}

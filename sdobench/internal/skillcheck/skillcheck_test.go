// Package skillcheck keeps the fault-pipeline skills short and well formed.
package skillcheck

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// maxBytes caps a fault-* skill: they are read in full by every pipeline agent.
const maxBytes = 2560

func TestFaultSkills(t *testing.T) {
	dirs, err := filepath.Glob("../../.agents/skills/fault-*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no fault-* skills found: %v", err)
	}
	for _, dir := range dirs {
		name := filepath.Base(dir)
		b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if len(b) > maxBytes {
			t.Errorf("%s: SKILL.md is %d bytes, limit %d", name, len(b), maxBytes)
		}
		s := string(b)
		if !strings.HasPrefix(s, "---\nname: "+name+"\ndescription: ") {
			t.Errorf("%s: frontmatter must start with name: %s and a description", name, name)
		}
	}
}

// skillRef finds a skill named in backticks: a fault-* skill, or one that was
// folded into them.
var skillRef = regexp.MustCompile("`(fault-[a-z]+|app-faults|validate-faults)`")

// TestSkillReferencesResolve fails when a skill, AGENTS.md, the README or a doc
// names a fault skill that does not exist (one that was deleted or folded).
func TestSkillReferencesResolve(t *testing.T) {
	files, _ := filepath.Glob("../../.agents/skills/*/SKILL.md")
	more, _ := filepath.Glob("../../docs/*.md")
	files = append(files, more...)
	files = append(files, "../../AGENTS.md", "../../README.md")
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		for _, m := range skillRef.FindAllStringSubmatch(string(b), -1) {
			if _, err := os.Stat(filepath.Join("../../.agents/skills", m[1], "SKILL.md")); err != nil {
				t.Errorf("%s names skill %q, which does not exist", f, m[1])
			}
		}
	}
}

// TestFaultSkillsAreAuthorCheckAndPipeline keeps the set at the two working
// skills and the short orchestration page.
func TestFaultSkillsAreAuthorCheckAndPipeline(t *testing.T) {
	dirs, _ := filepath.Glob("../../.agents/skills/fault-*")
	var got []string
	for _, d := range dirs {
		got = append(got, filepath.Base(d))
	}
	if strings.Join(got, " ") != "fault-author fault-check fault-pipeline" {
		t.Errorf("fault skills %v, want fault-author fault-check fault-pipeline", got)
	}
}

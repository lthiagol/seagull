package server

import (
	"regexp"
	"strings"
	"testing"

	"github.com/lthiagol/seagull/internal/skill"
)

// TestSkillRoutesExist checks the skill's routes against the route table: it
// names no route that is not served, and lists every one that only reads.
func TestSkillRoutesExist(t *testing.T) {
	doc := skill.Render("test")
	param := regexp.MustCompile(`\{[^}]*\}`)
	served := map[string]bool{}
	for _, r := range newRoutes(&handler{b: newFake()}).list {
		served[param.ReplaceAllString(r.path, "{}")] = true
		if r.method == "GET" && !strings.Contains(doc, "`"+r.path+"`") && !strings.Contains(doc, "`"+r.path+"?") {
			t.Errorf("the skill does not list GET %s", r.path)
		}
	}
	for _, m := range regexp.MustCompile("`(/v1/[^`?]+)").FindAllStringSubmatch(doc, -1) {
		if !served[param.ReplaceAllString(m[1], "{}")] {
			t.Errorf("the skill names %s, which is not served", m[1])
		}
	}
}

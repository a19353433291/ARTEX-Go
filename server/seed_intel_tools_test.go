package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinIntelToolsSpecsValid(t *testing.T) {
	if len(builtinIntelTools) != 5 {
		t.Fatalf("want 5 builtin intel tools, got %d", len(builtinIntelTools))
	}
	seen := map[string]bool{}
	for _, spec := range builtinIntelTools {
		if !reToolKey.MatchString(spec.key) {
			t.Errorf("invalid tool key %q", spec.key)
		}
		if seen[spec.key] {
			t.Errorf("duplicate tool key %q", spec.key)
		}
		seen[spec.key] = true
		if !json.Valid([]byte(spec.schema)) {
			t.Errorf("%s has invalid schema JSON", spec.key)
		}
		if strings.Contains(spec.code, "/opt/artex") {
			t.Errorf("%s code must not hardcode /opt/artex paths", spec.key)
		}
		if !strings.Contains(spec.code, "ARTEX_SKILL_DIR") {
			t.Errorf("%s code should resolve intel_common via ARTEX_SKILL_DIR", spec.key)
		}
	}
	if _, err := os.Stat(filepath.Join("..", "skills", "intel-asset-lookup", "scripts", "intel_common.py")); err != nil {
		t.Errorf("shipped intel_common.py missing: %v", err)
	}
}

func TestCustomAgentSkillVisibilityMatchesShippedSkills(t *testing.T) {
	for _, item := range customAgentSkillVisibility {
		skillMD := filepath.Join("..", "skills", item.skillName, "SKILL.md")
		if _, err := os.Stat(skillMD); err != nil {
			t.Errorf("customAgentSkillVisibility references %q but %s missing: %v", item.skillName, skillMD, err)
		}
	}
}

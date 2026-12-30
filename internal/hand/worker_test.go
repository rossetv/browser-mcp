package hand

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// The extension's permission would let it read and steer every page.
func TestTheExtensionUsesDevToolsForTheListOfTabsAlone(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("../../image/extension/*.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("no extension: %v", err)
	}
	list := regexp.MustCompile(`chrome\.debugger\.getTargets\(\)`)
	other := regexp.MustCompile(`\bdebugger\b|\bsendCommand\b|\.attach\b`)
	for _, file := range files {
		code, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := other.FindAllString(list.ReplaceAllString(string(code), ""), -1); found != nil {
			t.Errorf("%s has %q", filepath.Base(file), found)
		}
	}
}

package main

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The development parts, the certificate authority above all, must never be part of the product.
func TestTheProductHoldsNoDevelopmentPart(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", "browser-mcp/cmd/browser-mcp").Output()
	if err != nil {
		t.Fatal(err)
	}
	deps := strings.Fields(string(out))
	for _, part := range []string{"browser-mcp/internal/devaccess", "browser-mcp/cmd/dev", "browser-mcp/cmd/dev/samplesite"} {
		if slices.Contains(deps, part) {
			t.Errorf("the product is built with %s", part)
		}
	}

	file, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	stages := strings.Split("\n"+string(file), "\nFROM ")
	last := stages[len(stages)-1]
	if !strings.HasPrefix(last, "base\n") || strings.Contains(last, "dev") {
		t.Errorf("the last stage, which a plain build makes, is not the product's:\nFROM %s", last)
	}
}

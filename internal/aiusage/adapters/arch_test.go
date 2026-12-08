package adapters

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every platform AI call must pass the budget guard: the raw provider constructor may only be called by PlatformGenerator
// (and by tests). A new call site that builds its own generator would bypass every limit.
func TestOnlyPlatformGeneratorBuildsPlatformAI(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	var offenders []string
	for _, dir := range []string{"internal", "apps"} {
		_ = filepath.Walk(filepath.Join(root, dir), func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), ".NewTextGenerator(") && !strings.HasSuffix(filepath.ToSlash(path), "internal/aiusage/adapters/platform.go") {
				offenders = append(offenders, path)
			}
			return nil
		})
	}
	if len(offenders) > 0 {
		t.Fatalf("platform AI built without the budget guard (use aiusage/adapters.PlatformGenerator): %v", offenders)
	}
}

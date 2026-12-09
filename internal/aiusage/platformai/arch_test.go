package platformai

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every platform AI call must pass the budget guard: the raw provider constructor may only be called by PlatformGenerator / PlatformChat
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
			src := string(b)
			if (strings.Contains(src, ".NewTextGenerator(") || strings.Contains(src, ".NewChatGenerator(")) && !strings.HasSuffix(filepath.ToSlash(path), "internal/aiusage/platformai/platformai.go") {
				offenders = append(offenders, path)
			}
			return nil
		})
	}
	if len(offenders) > 0 {
		t.Fatalf("platform AI built without the budget guard (use aiusage/platformai.PlatformGenerator / PlatformChat): %v", offenders)
	}
}

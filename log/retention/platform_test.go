package retention

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// DHF-TEST: keel/requirement-199
func TestLogPackagesCrossCompile(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, goos := range []string{"darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			cmd := exec.Command("go", "build", "./log/...")
			cmd.Dir = root
			cmd.Env = append(os.Environ(), "GOOS="+goos, "CGO_ENABLED=0")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
		})
	}
}

package mediagate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNeedsGate(t *testing.T) {
	for target, want := range map[string]bool{
		"000172": false, "000238": false, "000239": true, "000240": true, "239": true,
		"000239_retention_policy": true, "": true, "abc": true, "v239": true, "000099": false,
	} {
		if got := NeedsGate(target); got != want {
			t.Errorf("NeedsGate(%q) = %v, quero %v", target, got, want)
		}
	}
}

type fakeMigrate struct{ ups []string }

func (f *fakeMigrate) Up(_ context.Context, target, _ string) error {
	f.ups = append(f.ups, target)
	return nil
}
func (f *fakeMigrate) Status(context.Context) (string, error) { return "ok", nil }

func TestGatedMigrate_BlocksUpWhenCheckFails(t *testing.T) {
	inner := &fakeMigrate{}
	g := GatedMigrate{Inner: inner, Check: func(context.Context, string, ...string) (string, error) { return "BLOCK", ErrBlocked }}
	if err := g.Up(context.Background(), "000239", "sha256:x"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("esperava ErrBlocked, veio %v", err)
	}
	if len(inner.ups) != 0 {
		t.Fatalf("a migration NUNCA pode ser aplicada com o gate bloqueado: %v", inner.ups)
	}
}

func TestGatedMigrate_PassesWhenCheckPassesAndSkipsBelow239(t *testing.T) {
	inner := &fakeMigrate{}
	calls := 0
	g := GatedMigrate{Inner: inner, Check: func(_ context.Context, mode string, _ ...string) (string, error) {
		calls++
		if mode != ModeApply {
			t.Errorf("modo %q, quero apply", mode)
		}
		return "PASS", nil
	}}
	if err := g.Up(context.Background(), "000240", "x"); err != nil {
		t.Fatal(err)
	}
	if err := g.Up(context.Background(), "000172", "x"); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || len(inner.ups) != 2 {
		t.Fatalf("o gate só vale para >= 239 (calls=%d ups=%v)", calls, inner.ups)
	}
}

func writeStub(t *testing.T, code int) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "check.sh")
	body := "#!/bin/bash\necho \"args: $*\"\nexit " + string(rune('0'+code)) + "\n"
	if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRun_ExitCodes(t *testing.T) {
	t.Setenv(EnvCheckScript, writeStub(t, 0))
	out, err := Run(context.Background(), ModeRollback, "--active-holds", "2")
	if err != nil || !strings.Contains(out, "args: --mode rollback --active-holds 2") {
		t.Fatalf("PASS esperado, out=%q err=%v", out, err)
	}
	for _, code := range []int{1, 2} {
		t.Setenv(EnvCheckScript, writeStub(t, code))
		if _, err := Run(context.Background(), ModeApply); !errors.Is(err, ErrBlocked) {
			t.Fatalf("exit %d deve bloquear, veio %v", code, err)
		}
	}
	t.Setenv(EnvCheckScript, filepath.Join(t.TempDir(), "nao-existe.sh"))
	if _, err := Run(context.Background(), ModeApply); !errors.Is(err, ErrBlocked) {
		t.Fatalf("script de checagem ausente deve bloquear (falha fecha), veio %v", err)
	}
}

// repoRoot sobe até o go.mod.
func repoRoot(t *testing.T) string {
	t.Helper()
	d, _ := os.Getwd()
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		d = filepath.Dir(d)
	}
	t.Fatal("go.mod não encontrado")
	return ""
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	b, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

// host monta um "host" descartável (scripts/ novo ou antigo + um crontab dump) e aponta o ambiente
// MEDIA_PREREQ_* para ele. Nada toca o host real nem o crontab real.
func host(t *testing.T, old bool) {
	t.Helper()
	root := repoRoot(t)
	h := t.TempDir()
	copyFile(t, filepath.Join(root, "scripts/backup-omnira-media.sh"), filepath.Join(h, "scripts/backup-omnira-media.sh"))
	copyFile(t, filepath.Join(root, "scripts/lib/backup-cloud.sh"), filepath.Join(h, "scripts/lib/backup-cloud.sh"))
	copyFile(t, filepath.Join(root, "scripts/sql/held-media-paths.sql"), filepath.Join(h, "scripts/sql/held-media-paths.sql"))
	if old { // o estado antigo: sem marcador de contrato, com a poda por idade
		b, _ := os.ReadFile(filepath.Join(h, "scripts/backup-omnira-media.sh"))
		var keep []string
		for _, l := range strings.Split(string(b), "\n") {
			if !strings.HasPrefix(l, "MEDIA_BACKUP_CONTRACT=") {
				keep = append(keep, l)
			}
		}
		if err := os.WriteFile(filepath.Join(h, "scripts/backup-omnira-media.sh"), []byte(strings.Join(keep, "\n")), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	media := filepath.Join(h, "media")
	if err := os.MkdirAll(media, 0o755); err != nil {
		t.Fatal(err)
	}
	cron := filepath.Join(h, "crontab")
	if err := os.WriteFile(cron, []byte("35 * * * * cd "+h+" && MEDIA_SRC="+media+" ./scripts/backup-omnira-media.sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvCheckScript, filepath.Join(root, "scripts/backup-media-prereq-check.sh"))
	t.Setenv("MEDIA_PREREQ_REPO_ROOT", h)
	t.Setenv("MEDIA_PREREQ_SCHEDULES", cron)
	t.Setenv("MEDIA_PREREQ_EXTERNAL_MOUNT", "none")
	os.Unsetenv("MEDIA_BACKUP_PRUNE")
}

func TestRealChecker_BlocksOldScriptAndMigrateNeverRuns(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash ausente")
	}
	host(t, true)
	inner := &fakeMigrate{}
	err := WrapMigrate(inner).Up(context.Background(), "000239", "sha256:x")
	if !errors.Is(err, ErrBlocked) || !strings.Contains(err.Error(), "OLD media backup") {
		t.Fatalf("o script antigo deve bloquear a migration 239: %v", err)
	}
	if len(inner.ups) != 0 {
		t.Fatal("migration aplicada apesar do bloqueio")
	}
}

func TestRealChecker_ReleasesNewScriptButBlocksPruneOn(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash ausente")
	}
	host(t, false)
	inner := &fakeMigrate{}
	if err := WrapMigrate(inner).Up(context.Background(), "000239", "sha256:x"); err != nil {
		t.Fatalf("script novo + agendado + prune off deve liberar: %v", err)
	}
	if len(inner.ups) != 1 {
		t.Fatal("a migration deveria ter sido aplicada")
	}
	t.Setenv("MEDIA_BACKUP_PRUNE", "on")
	if err := WrapMigrate(&fakeMigrate{}).Up(context.Background(), "000239", "x"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("prune on deve bloquear: %v", err)
	}
}

func TestRealChecker_BlocksLegacyScheduledCommandThatDeletesUnderTheBackupRoots(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash ausente")
	}
	host(t, false)
	legacy := filepath.Join(t.TempDir(), "nightly.sh")
	if err := os.WriteFile(legacy, []byte("#!/bin/bash\nfind /mnt/omnira-backup-external/Backup/omnira_media -mtime +90 -delete\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cron := os.Getenv("MEDIA_PREREQ_SCHEDULES")
	b, _ := os.ReadFile(cron)
	if err := os.WriteFile(cron, append(b, []byte("10 2 * * * "+legacy+"\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	err := WrapMigrate(&fakeMigrate{}).Up(context.Background(), "000239", "x")
	if !errors.Is(err, ErrBlocked) || !strings.Contains(err.Error(), "nightly.sh") {
		t.Fatalf("um comando agendado legado que apaga sob as raízes do backup deve bloquear: %v", err)
	}
}

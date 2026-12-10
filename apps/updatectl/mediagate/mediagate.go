// Package mediagate é o pré-requisito VERIFICÁVEL (HML.05) do processo de atualização existente
// (apps/updatectl + apps/update-agent, ADR 0054) para a retenção legal: antes de aplicar a
// migration 239 (retention_legal_holds) — ou qualquer release posterior — o backup de mídia
// agendado neste host precisa ser o script NOVO, consciente de hold (scripts/backup-omnira-media.sh,
// contrato >= 2), com MEDIA_BACKUP_PRUNE=off. O script antigo (find -mtime +N -delete) não conhece
// holds e poderia apagar a cópia de uma evidência retida.
//
// Não é um módulo de atualização novo: é uma checagem fina chamada pelos pontos que já existem
// (updatectl start / reconcile / rollback / media-prereq e a MigrateRunner do daemon). A decisão
// vive em scripts/backup-media-prereq-check.sh (somente leitura; recebe o agendamento como
// ARQUIVOS, nunca lê o crontab real); aqui só se decide QUANDO chamá-lo e se falha fecha.
//
// Configuração (EnvironmentFile do agente, /etc/omnira/update-agent.env): MEDIA_PREREQ_* (ver o
// cabeçalho do script) e OMNIRA_AGENT_MEDIA_PREREQ_CHECK (caminho do script; default
// scripts/backup-media-prereq-check.sh, relativo ao WorkingDirectory). Sem flag de bypass.
package mediagate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/omnira/omnira/internal/platformrelease/agent"
)

// HoldMigration é a migration que cria retention_legal_holds (migrations/000239_retention_policy).
const HoldMigration = 239

// EnvCheckScript sobrescreve o caminho do script de checagem.
const EnvCheckScript = "OMNIRA_AGENT_MEDIA_PREREQ_CHECK"

const defaultCheckScript = "scripts/backup-media-prereq-check.sh"

// Modos do script.
const (
	ModeApply    = "apply"
	ModeRollback = "rollback"
)

// ErrBlocked indica que o pré-requisito NÃO foi satisfeito (ou não pôde ser verificado): a
// implantação/rollback deve parar. Falha sempre fecha.
var ErrBlocked = errors.New("pré-requisito do backup de mídia (retenção legal) NÃO satisfeito — implantação bloqueada")

// NeedsGate diz se aplicar migrations até `target` exige o pré-requisito: target >= 239. Um alvo
// que não começa por dígitos não pode ser comparado — fecha (true).
func NeedsGate(target string) bool {
	i := 0
	for i < len(target) && target[i] >= '0' && target[i] <= '9' {
		i++
	}
	if i == 0 {
		return true
	}
	n, err := strconv.Atoi(target[:i])
	if err != nil {
		return true
	}
	return n >= HoldMigration
}

// Checker executa a checagem. Devolve a saída do script e nil só em PASS.
type Checker func(ctx context.Context, mode string, extraArgs ...string) (string, error)

// Run é o Checker real: executa scripts/backup-media-prereq-check.sh. Qualquer coisa que não seja
// exit 0 (BLOCK, uso incorreto, script ausente, timeout) vira erro que envolve ErrBlocked.
func Run(ctx context.Context, mode string, extraArgs ...string) (string, error) {
	script := os.Getenv(EnvCheckScript)
	if script == "" {
		script = defaultCheckScript
	}
	if _, err := os.Stat(script); err != nil {
		return "", fmt.Errorf("%w: script de checagem %s não encontrado (%v); rode o agente/CLI a partir do WorkingDirectory do repositório ou defina %s", ErrBlocked, script, err, EnvCheckScript)
	}
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	args := append([]string{script, "--mode", mode}, extraArgs...)
	out, err := exec.CommandContext(cctx, "bash", args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return text, fmt.Errorf("%w:\n%s", ErrBlocked, indent(text))
	}
	return text, nil
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}

// Require chama check (no modo dado) quando o alvo de migration exige o gate; nil se não exige ou se passa.
func Require(ctx context.Context, check Checker, mode, target string, extraArgs ...string) error {
	if !NeedsGate(target) {
		return nil
	}
	if check == nil {
		check = Run
	}
	_, err := check(ctx, mode, extraArgs...)
	return err
}

// GatedMigrate decora um MigrateRunner: nenhum `Up` até um alvo >= 239 acontece sem o pré-requisito
// (mesmo que o run tenha sido criado por outro caminho que não 'start', ou retomado depois que o
// host mudou). Status passa direto.
type GatedMigrate struct {
	Inner agent.MigrateRunner
	Check Checker // nil = Run
}

// WrapMigrate devolve inner protegido pelo gate.
func WrapMigrate(inner agent.MigrateRunner) agent.MigrateRunner {
	return GatedMigrate{Inner: inner}
}

func (g GatedMigrate) Up(ctx context.Context, target, checksumBundle string) error {
	if err := Require(ctx, g.Check, ModeApply, target); err != nil {
		return fmt.Errorf("migrate bloqueado antes de aplicar até %s: %w", target, err)
	}
	return g.Inner.Up(ctx, target, checksumBundle)
}

func (g GatedMigrate) Status(ctx context.Context) (string, error) { return g.Inner.Status(ctx) }

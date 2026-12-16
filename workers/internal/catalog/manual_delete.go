package catalog

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ErrNotManual: DeleteManual só apaga veiculação lançada à mão.
var ErrNotManual = errors.New("detection is not manual")

// DeleteManual apaga UMA veiculação manual e refecha as células-dia dela na
// MESMA transação (mutateApprovedSet → resettleCells → settleCellDay sem tocada
// nova): a vaga que ela ocupava na cota volta a ser déficit, e a tocada fora da
// faixa que tinha virado bonus volta a out_slot. A projeção
// (detection_campaigns) cai junto pelo ON DELETE CASCADE da FK (migration 0041).
//
// O refechamento tem de ser aqui: o projrecon só olha 48 h para trás e não
// alcançaria uma célula antiga.
//
// Não há botão na tela para isto: nasceu para o --desfazer do
// cmd/passivo-plataforma-anterior. Linha inexistente = no-op (como o
// mutateApprovedSet); linha automática = ErrNotManual, sem apagar nada.
func (d *Detections) DeleteManual(ctx context.Context, id uuid.UUID, detectedAt time.Time) error {
	return d.mutateApprovedSet(ctx, id, &detectedAt, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`DELETE FROM detections WHERE id = $1 AND detected_at = $2 AND manual_at IS NOT NULL`,
			id, detectedAt)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotManual
		}
		return nil
	})
}

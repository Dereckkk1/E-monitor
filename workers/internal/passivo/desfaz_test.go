package passivo

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/calendar"
	"radiocheck/internal/catalog"
)

func TestDesfaz_ApagaEAsCelulasVoltamAFechar(t *testing.T) {
	w := montaMundo(t)
	_, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 5, w.manuaisDoPassivo(t))

	// Ensaio do desfazer: conta, não apaga.
	ensaio := Opcoes{Corte: "2026-09-01", Desfazer: true, So: &w.camp, Lote: 200}
	res, err := Desfaz(w.ctx, w.pool, ensaio, io.Discard)
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Equal(t, 5, res[0].manuais)
	require.Zero(t, res[0].apagadas)
	require.Equal(t, 5, w.manuaisDoPassivo(t))
	var buf bytes.Buffer
	ImprimeDesfazer(&buf, ensaio, res)
	require.Contains(t, buf.String(), "ENSAIO DO DESFAZER")

	aplicar := Opcoes{Corte: "2026-09-01", Desfazer: true, Aplicar: true, So: &w.camp, Lote: 2}
	res, err = Desfaz(w.ctx, w.pool, aplicar, io.Discard)
	require.NoError(t, err)
	require.Len(t, res, 1)
	require.Equal(t, 5, res[0].apagadas)
	require.Equal(t, 6, res[0].sobra, "A 30/08 (2) + A 31/08 (2) + B 20/08 (1) + C 30/08 (1)")
	require.Zero(t, w.manuaisDoPassivo(t))
	require.Equal(t, 2, w.deficit(t, w.stA, "2026-08-30"), "o déficit voltou")
	require.Equal(t, 1, w.deficit(t, w.stB, "2026-08-20"))
	require.Equal(t, "out_slot", w.categoria(t, w.foraDaFaixa), "a cota reabriu: a de fora da faixa volta a out_slot")
	buf.Reset()
	ImprimeDesfazer(&buf, aplicar, res)
	require.Contains(t, buf.String(), "DESFEITO: 5 de 5")
}

// Só a nota exata E antes do corte: a manual da tela (outra nota) e a manual com
// a nota depois do corte ficam.
func TestDesfaz_SoApagaANotaAntesDoCorte(t *testing.T) {
	w := montaMundo(t)
	dets := catalog.NewDetections(w.pool)
	_, err := dets.CreateManual(w.ctx, catalog.CreateManualInput{
		StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt: time.Date(2026, 8, 31, 9, 0, 0, 0, calendar.BR), ManualBy: w.admin,
		ManualNote: "comprovante da rádio",
	})
	require.NoError(t, err)
	_, err = dets.CreateManual(w.ctx, catalog.CreateManualInput{
		StationID: w.stA, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt: time.Date(2026, 9, 1, 9, 0, 0, 0, calendar.BR), ManualBy: w.admin,
		ManualNote: Nota,
	})
	require.NoError(t, err)

	res, err := Desfaz(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Desfazer: true, Aplicar: true, So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	require.Empty(t, res, "nenhuma manual do passivo antes do corte")
	var n int
	require.NoError(t, w.pool.QueryRow(w.ctx,
		`SELECT count(*) FROM detections WHERE campaign_id = $1 AND manual_at IS NOT NULL`, w.camp).Scan(&n))
	require.Equal(t, 2, n)
}

// O --desfazer mostra quem lançou (manual_by) as manuais que apagaria e aceita
// --ator como filtro: só as manuais daquele ator saem.
func TestDesfaz_PorAtor(t *testing.T) {
	w := montaMundo(t)
	_, err := Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, So: &w.camp, Lote: 200}, io.Discard)
	require.NoError(t, err)
	var outro uuid.UUID
	outroEmail := "outro-" + uuid.NewString()[:8] + "@teste.local"
	require.NoError(t, w.pool.QueryRow(w.ctx,
		`INSERT INTO users (email, password_hash, role, name) VALUES ($1, 'x', 'admin', 'Outro Admin') RETURNING id`,
		outroEmail).Scan(&outro))
	t.Cleanup(func() { w.pool.Exec(context.Background(), `DELETE FROM users WHERE id = $1`, outro) })
	_, err = catalog.NewDetections(w.pool).CreateManual(w.ctx, catalog.CreateManualInput{
		StationID: w.stB, CommercialID: w.mat, CampaignID: w.camp,
		DetectedAt: time.Date(2026, 8, 20, 15, 30, 0, 0, calendar.BR), ManualBy: outro, ManualNote: Nota,
	})
	require.NoError(t, err)
	var adminEmail string
	require.NoError(t, w.pool.QueryRow(w.ctx, `SELECT email FROM users WHERE id = $1`, w.admin).Scan(&adminEmail))

	ensaio := Opcoes{Corte: "2026-09-01", Desfazer: true, So: &w.camp, Lote: 200}
	res, err := Desfaz(w.ctx, w.pool, ensaio, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 6, res[0].manuais)
	require.Equal(t, map[string]int{adminEmail: 5, outroEmail + " (Outro Admin)": 1}, res[0].autores)
	var buf bytes.Buffer
	ImprimeDesfazer(&buf, ensaio, res)
	require.Contains(t, buf.String(), "por quem lançou")
	require.Contains(t, buf.String(), outroEmail+" (Outro Admin): 1")
	require.Contains(t, buf.String(), adminEmail+": 5")

	soOutro := ensaio
	soOutro.Ator = outro
	res, err = Desfaz(w.ctx, w.pool, soOutro, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 1, res[0].manuais)
	buf.Reset()
	ImprimeDesfazer(&buf, soOutro, res)
	require.Contains(t, buf.String(), "só as de manual_by = "+outro.String())

	soOutro.Aplicar = true
	res, err = Desfaz(w.ctx, w.pool, soOutro, io.Discard)
	require.NoError(t, err)
	require.Equal(t, 1, res[0].apagadas)
	require.Equal(t, 5, w.manuaisDoPassivo(t), "as do outro ator ficaram")
	var doOutro int
	require.NoError(t, w.pool.QueryRow(w.ctx,
		`SELECT count(*) FROM detections WHERE campaign_id = $1 AND manual_by = $2`, w.camp, outro).Scan(&doOutro))
	require.Zero(t, doOutro)
}

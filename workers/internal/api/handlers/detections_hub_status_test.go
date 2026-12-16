package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/mcp/mcptest"
)

// Sugestão #44 (spec do hub 2026-12-16-cs-situacao-falhas-emonitor-design §4.3, F5):
// o GET /campaigns/{id}/daily-summary — a leitura da grade de /detections e da
// janela do dia — traz, por célula-dia, a situação que o hub mandou, só onde ainda
// há déficit, com o MESMO escopo de cliente da leitura de hoje.

func sfPoe(t *testing.T, ctx context.Context, pool *pgxpool.Pool, campanha, emissora, tipo uuid.UUID,
	dia, situacao string, falhas, pagas int, pagoEm []string, resto *string) {
	t.Helper()
	_, err := pool.Exec(ctx, `
		INSERT INTO hub_failure_status
		  (campaign_id, station_id, type_id, day, situation, failures, paid, paid_on, remainder, snapshot_at, computed_until)
		VALUES ($1, $2, $3, $4::date, $5, $6, $7, ($8::text[])::date[], $9, '2026-12-15T13:00:00Z', '2026-12-15')`,
		campanha, emissora, tipo, dia, situacao, falhas, pagas, pagoEm, resto)
	require.NoError(t, err)
}

func sfLinhaDoDia(t *testing.T, rec *httptest.ResponseRecorder, dia string) map[string]any {
	t.Helper()
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var rows []map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &rows))
	for _, r := range rows {
		if strings.HasPrefix(r["for_date"].(string), dia) {
			return r
		}
	}
	t.Fatalf("sem linha para %s em %s", dia, rec.Body.String())
	return nil
}

func TestSituacaoFalhas_DailySummaryTrazASituacaoComOEscopoDeHoje(t *testing.T) {
	c := covANewDetCen(t)
	// 11/06: regra de 1/dia e nenhuma tocada → déficit 1. 10/06: cota cheia (det1)
	// → sem déficit, mesmo com linha no hub_failure_status.
	sfPoe(t, c.ctx, c.pool, c.campanha, c.emissora, c.tipo, "2026-06-11", "bonificada", 1, 1, []string{"2026-06-13"}, nil)
	sfPoe(t, c.ctx, c.pool, c.campanha, c.emissora, c.tipo, "2026-06-10", "em_verificacao", 1, 0, []string{}, nil)

	// Outra empresa, com falha e situação próprias.
	clienteOutro, campOutra, _ := c.outroCliente(t)
	estOutra := mcptest.Emissora(t, c.ctx, c.pool, "Rádio Outra 2 FM", 500)
	tipoOutro := mcptest.TipoMaterial(t, c.ctx, c.pool, "Spot Outro 2")
	mcptest.Regra(t, c.ctx, c.pool, campOutra, tipoOutro, estOutra, "2026-06-01", "2026-06-30", 127, "10:00", "12:00", 1)
	sfPoe(t, c.ctx, c.pool, campOutra, estOutra, tipoOutro, "2026-06-11", "falhou", 1, 0, []string{}, nil)

	base := "/campaigns/" + c.campanha.String() + "/daily-summary?from=2026-06-10&to=2026-06-11"
	outra := "/campaigns/" + campOutra.String() + "/daily-summary?from=2026-06-10&to=2026-06-11"

	confere := func(t *testing.T, rec *httptest.ResponseRecorder) {
		t.Helper()
		falha := sfLinhaDoDia(t, rec, "2026-06-11")
		assert.EqualValues(t, 1, falha["deficit"])
		hs, ok := falha["hub_status"].(map[string]any)
		require.True(t, ok, "hub_status no dia com déficit: %v", falha)
		assert.Equal(t, "bonificada", hs["situation"])
		assert.EqualValues(t, 1, hs["failures"])
		assert.EqualValues(t, 1, hs["paid"])
		assert.Equal(t, []any{"2026-06-13"}, hs["paid_on"])
		assert.Nil(t, hs["remainder"])
		assert.Equal(t, "2026-12-15T13:00:00Z", hs["snapshot_at"])

		cheio := sfLinhaDoDia(t, rec, "2026-06-10")
		assert.EqualValues(t, 0, cheio["deficit"])
		v, tem := cheio["hub_status"]
		assert.True(t, tem, "a chave existe sempre")
		assert.Nil(t, v, "F5: sem déficit não há situação, mesmo com linha no hub_failure_status")
	}

	t.Run("interno", func(t *testing.T) { confere(t, c.get(c.adminR(), base)) })
	t.Run("cliente dono", func(t *testing.T) {
		confere(t, c.get(c.router(covAClaims("viewer", uuid.New(), c.cliente)), base))
	})
	t.Run("cliente de outra empresa não vê", func(t *testing.T) {
		rec := c.get(c.router(covAClaims("viewer", uuid.New(), c.cliente)), outra)
		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.NotContains(t, rec.Body.String(), "falhou")
	})
	t.Run("o outro cliente vê só a dele", func(t *testing.T) {
		vr := c.router(covAClaims("viewer", uuid.New(), clienteOutro))
		hs, ok := sfLinhaDoDia(t, c.get(vr, outra), "2026-06-11")["hub_status"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "falhou", hs["situation"])
		assert.Equal(t, []any{}, hs["paid_on"])
		assert.Equal(t, http.StatusNotFound, c.get(vr, base).Code)
	})
}

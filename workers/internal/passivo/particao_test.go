package passivo

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/catalog"
)

// Uma campanha com déficit num mês sem partição de detections (nov/2025: o
// banco de teste tem de 2026-01 em diante, como a produção tem do mês em que a
// tabela nasceu em diante). Antes, o INSERT estourava 23514 e o --aplicar parava
// ali, sempre no mesmo lugar, sem chegar às campanhas seguintes; o ensaio não
// avisava. Agora a célula vai para as puladas e o resto segue.
func TestLanca_MesSemParticaoVaiParaAsPuladas(t *testing.T) {
	w := montaMundo(t)
	var cliente uuid.UUID
	require.NoError(t, w.pool.QueryRow(w.ctx, `SELECT client_id FROM campaigns WHERE id = $1`, w.camp).Scan(&cliente))
	c, err := catalog.NewCampaigns(w.pool).Create(w.ctx, catalog.CreateCampaignInput{
		Name: w.prefixo + " 2025", ClientID: cliente, // "… 2025" vem antes de "… ativa": processada primeiro
		StartDate: diaCivil("2025-11-01"), EndDate: diaCivil("2025-11-30"), TargetStations: []uuid.UUID{},
	})
	require.NoError(t, err)
	velha := c.ID
	t.Cleanup(func() { w.pool.Exec(context.Background(), `DELETE FROM campaigns WHERE id = $1`, velha) })
	require.NoError(t, catalog.NewCampaignMaterials(w.pool).Link(w.ctx, velha, w.mat, []uuid.UUID{w.stA}))
	_, err = catalog.NewDistributionRules(w.pool).Create(w.ctx, catalog.CreateDistributionRuleInput{
		CampaignID: velha, TypeID: w.tipo, StationIDs: []uuid.UUID{w.stA}, MaterialIDs: []uuid.UUID{},
		StartDate: diaCivil("2025-11-10"), EndDate: diaCivil("2025-11-10"), WeekdayMask: 127,
		TimeStart: "08:00", TimeEnd: "12:00", PlaysPerDay: 1,
	})
	require.NoError(t, err)
	tem, err := catalog.NewDetections(w.pool).HasPartitionFor(w.ctx, sp("2025-11-10", 0, 0))
	require.NoError(t, err)
	require.False(t, tem, "pré-condição: nov/2025 sem partição")

	porCampanha := func(res []Resultado) map[uuid.UUID]Resultado {
		m := map[uuid.UUID]Resultado{}
		for _, r := range res {
			m[r.id] = r
		}
		return m
	}

	ensaio := Opcoes{Corte: "2026-09-01", Lote: 200}
	res, err := Lanca(w.ctx, w.pool, ensaio, io.Discard)
	require.NoError(t, err)
	r := porCampanha(res)[velha]
	require.Zero(t, r.aCriar)
	require.Len(t, r.puladas, 1)
	require.Equal(t, motivoSemParticao, r.puladas[0].motivo)
	require.Equal(t, "2025-11-10", r.puladas[0].dia)
	var buf bytes.Buffer
	ImprimeLancamento(&buf, ensaio, Avisos{}, res)
	require.Contains(t, buf.String(), "sem partição de detections para o mês")

	res, err = Lanca(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Aplicar: true, Ator: w.admin, Lote: 200}, io.Discard)
	require.NoError(t, err, "a campanha sem partição não para o --aplicar")
	m := porCampanha(res)
	require.Zero(t, m[velha].criadas)
	require.Equal(t, 1, m[velha].sobra, "a célula de nov/2025 continua com déficit")
	require.Equal(t, 5, m[w.camp].criadas, "a campanha seguinte foi processada")
	require.Equal(t, 5, w.manuaisDoPassivo(t))
}

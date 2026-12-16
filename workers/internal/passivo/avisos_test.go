package passivo

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// O ensaio avisa, no topo, as regras e os ajustes (antes do corte) que terminam
// em 24:00 nas campanhas do escopo: a manual dessas células entraria out_slot e
// viraria ANOMALIA. Sem nenhum, nenhum aviso.
func TestAvisos_Fim2400NoTopoDoRelatorio(t *testing.T) {
	w := montaMundo(t)
	ensaio := Opcoes{Corte: "2026-09-01", So: &w.camp, Lote: 200}

	av, err := ConsultaAvisos(w.ctx, w.pool, ensaio)
	require.NoError(t, err)
	require.Empty(t, av.fim2400, "nenhuma faixa termina em 24:00")
	var buf bytes.Buffer
	ImprimeLancamento(&buf, ensaio, av, nil)
	require.NotContains(t, buf.String(), "AVISO")

	w.regraDeAAte2400(t)
	_, err = w.pool.Exec(w.ctx, `UPDATE distribution_overrides SET time_end = '24:00:00' WHERE campaign_id = $1`, w.camp)
	require.NoError(t, err)
	// A cancelada fica fora do escopo, com 24:00 ou sem.
	_, err = w.pool.Exec(w.ctx, `UPDATE distribution_rules SET time_end = '24:00:00' WHERE campaign_id = $1`, w.cancelada)
	require.NoError(t, err)

	av, err = ConsultaAvisos(w.ctx, w.pool, Opcoes{Corte: "2026-09-01", Lote: 200})
	require.NoError(t, err)
	var minha *fim2400
	for i := range av.fim2400 {
		require.NotEqual(t, w.cancelada, av.fim2400[i].id, "a cancelada não está no escopo")
		if av.fim2400[i].id == w.camp {
			minha = &av.fim2400[i]
		}
	}
	require.NotNil(t, minha)
	require.Equal(t, 1, minha.regras)
	require.Equal(t, 1, minha.ajustes)

	av, err = ConsultaAvisos(w.ctx, w.pool, ensaio)
	require.NoError(t, err)
	require.Len(t, av.fim2400, 1)
	res, err := Lanca(w.ctx, w.pool, ensaio, io.Discard)
	require.NoError(t, err)
	buf.Reset()
	ImprimeLancamento(&buf, ensaio, av, res)
	txt := buf.String()
	aviso := strings.Index(txt, "AVISO: 1 regra(s) e 1 ajuste(s) terminam em 24:00")
	require.GreaterOrEqual(t, aviso, 0, txt)
	require.Less(t, aviso, strings.Index(txt, "células com déficit:"), "o aviso vem antes das campanhas")
	require.Contains(t, txt, "1 regra(s), 1 ajuste(s)")
}

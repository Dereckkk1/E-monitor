package acoes

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/mcp/mcptest"
	"radiocheck/internal/metrics"
)

func recusaDe(t *testing.T, err error) *Recusa {
	t.Helper()
	var r *Recusa
	require.True(t, errors.As(err, &r), "esperava *Recusa, veio %T: %v", err, err)
	return r
}

func TestSegundosDoHorario(t *testing.T) {
	for entrada, esperado := range map[string]int{
		"00:00": 0, "08:00": 8 * 3600, "8:00": 8 * 3600, "23:59": 23*3600 + 59*60,
		"08:30:15": 8*3600 + 30*60 + 15, "24:00": 24 * 3600, "24:00:00": 24 * 3600,
	} {
		got, ok := segundosDoHorario(entrada)
		require.True(t, ok, entrada)
		require.Equal(t, esperado, got, entrada)
	}
	for _, ruim := range []string{"", "8", "25:00", "24:01", "10:60", "10:00:60", "ab:cd", "-1:00", "10:00:00:00", "0800"} {
		_, ok := segundosDoHorario(ruim)
		require.False(t, ok, ruim)
	}
}

func TestValidarRegra(t *testing.T) {
	ok := EntradaRegra{
		TipoID: uuid.New(), EmissoraIDs: []uuid.UUID{uuid.New()},
		Inicio: dia("2026-06-01"), Fim: dia("2026-06-30"),
		MascaraDias: 127, HoraInicio: "08:00", HoraFim: "12:00", InsercoesPorDia: 3,
	}
	require.NoError(t, validarRegra(ok))

	// O que a rota sempre aceitou continua aceito: máscara 0, 24:00, mesmo dia,
	// lista de emissoras vazia (mas não ausente).
	aceita := ok
	aceita.MascaraDias = 0
	aceita.HoraFim = "24:00"
	aceita.Fim = aceita.Inicio
	aceita.EmissoraIDs = []uuid.UUID{}
	require.NoError(t, validarRegra(aceita))
	// Horário que não é HH:MM fica para o Postgres decidir (H:MM é válido lá).
	aceita.HoraInicio = "8:00"
	require.NoError(t, validarRegra(aceita))

	for nome, mudar := range map[string]func(*EntradaRegra){
		"sem lista de emissoras":      func(e *EntradaRegra) { e.EmissoraIDs = nil },
		"máscara negativa":            func(e *EntradaRegra) { e.MascaraDias = -1 },
		"máscara acima de 127":        func(e *EntradaRegra) { e.MascaraDias = 128 },
		"zero inserções":              func(e *EntradaRegra) { e.InsercoesPorDia = 0 },
		"mais de 100 inserções":       func(e *EntradaRegra) { e.InsercoesPorDia = 101 },
		"data final antes da inicial": func(e *EntradaRegra) { e.Fim = dia("2026-05-31") },
		"hora final igual à inicial":  func(e *EntradaRegra) { e.HoraFim = "08:00" },
		"hora final antes da inicial": func(e *EntradaRegra) { e.HoraFim = "07:59" },
	} {
		t.Run(nome, func(t *testing.T) {
			e := ok
			mudar(&e)
			r := recusaDe(t, validarRegra(e))
			require.Equal(t, CodigoEntradaInvalida, r.Codigo)
			require.NotEmpty(t, r.Mensagem)
		})
	}
}

func TestCriarRegra_GravaERecategorizaOTipoDaRegra(t *testing.T) {
	c := novoCenario(t)

	regra, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))

	require.NoError(t, err)
	require.Equal(t, c.campanha, regra.CampaignID)
	require.Equal(t, "08:00", regra.TimeStart)
	require.Equal(t, 1, c.contaRegras(t))
	c.exigeCategoria(t, "in_slot") // a tocada das 10:30 cabe na faixa
}

func TestCriarRegra_SemEmSegundoPlanoEhGoroutine(t *testing.T) {
	c := novoCenario(t)
	c.srv.EmSegundoPlano = nil // produção

	_, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))

	require.NoError(t, err)
	require.Eventually(t, func() bool { p, b := c.categoria(t); return p == "in_slot" && b == "in_slot" },
		10*time.Second, 50*time.Millisecond)
}

func TestCriarRegra_EntradaInvalidaNaoGravaNada(t *testing.T) {
	c := novoCenario(t)
	e := c.entradaRegra(c.tipoA, "12:00", "08:00", 1)

	_, err := c.srv.CriarRegra(c.ctx, c.campanha, e)

	require.Equal(t, CodigoEntradaInvalida, recusaDe(t, err).Codigo)
	require.Zero(t, c.contaRegras(t))
	c.exigeCategoria(t, "bonus") // nada recategorizado
}

// Tipo inexistente: antes era "internal error" (500) por causa da FK; agora é
// uma recusa com o motivo.
func TestCriarRegra_TipoInexistenteViraRecusa(t *testing.T) {
	c := novoCenario(t)

	_, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(uuid.New(), "08:00", "12:00", 1))

	r := recusaDe(t, err)
	require.Equal(t, CodigoEntradaInvalida, r.Codigo)
	require.Contains(t, r.Mensagem, "tipo de material")
	require.Zero(t, c.contaRegras(t))
}

func TestCriarRegra_CampanhaInexistenteViraNaoEncontrado(t *testing.T) {
	c := novoCenario(t)

	_, err := c.srv.CriarRegra(c.ctx, uuid.New(), c.entradaRegra(c.tipoA, "08:00", "12:00", 1))

	require.Equal(t, CodigoNaoEncontrado, recusaDe(t, err).Codigo)
}

func TestCriarRegra_HorarioIlegivelViraRecusaDoBanco(t *testing.T) {
	c := novoCenario(t)
	e := c.entradaRegra(c.tipoA, "08:00", "meio-dia", 1)

	_, err := c.srv.CriarRegra(c.ctx, c.campanha, e)

	require.Equal(t, CodigoEntradaInvalida, recusaDe(t, err).Codigo)
	require.Zero(t, c.contaRegras(t))
}

// A falha da recategorização é registrada (métrica rule_create) e NÃO derruba a
// ação: a regra já foi gravada. Provocamos a falha apagando a regra antes de o
// gatilho assíncrono rodar (RecategorizeForRule faz Get da regra).
func TestCriarRegra_FalhaDaRecatEhRegistradaENaoDerrubaAAcao(t *testing.T) {
	c := novoCenario(t)
	var adiado func()
	c.srv.EmSegundoPlano = func(f func()) { adiado = f }
	antes := testutil.ToFloat64(metrics.RecategorizeFailures.WithLabelValues("rule_create"))

	regra, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)
	require.NotNil(t, adiado, "a recategorização foi entregue ao EmSegundoPlano")
	_, err = c.pool.Exec(c.ctx, `DELETE FROM distribution_rules WHERE id = $1`, regra.ID)
	require.NoError(t, err)
	adiado()

	require.Equal(t, antes+1, testutil.ToFloat64(metrics.RecategorizeFailures.WithLabelValues("rule_create")))
}

func TestEditarRegra_SubstituiTudoERecategoriza(t *testing.T) {
	c := novoCenario(t)
	regra, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)
	c.exigeCategoria(t, "in_slot")

	nova := c.entradaRegra(c.tipoA, "14:00", "18:00", 3)
	nova.Nome = "Tarde"
	require.NoError(t, c.srv.EditarRegra(c.ctx, c.campanha, regra.ID, nova))

	atual, err := c.srv.Regras.Get(c.ctx, regra.ID)
	require.NoError(t, err)
	require.Equal(t, "14:00", atual.TimeStart)
	require.EqualValues(t, 3, atual.PlaysPerDay)
	require.Equal(t, "Tarde", atual.Name)
	c.exigeCategoria(t, "out_slot") // saiu da faixa, cota em aberto
}

func TestEditarRegra_EntradaInvalidaNaoGrava(t *testing.T) {
	c := novoCenario(t)
	regra, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)

	ruim := c.entradaRegra(c.tipoA, "08:00", "12:00", 0)
	err = c.srv.EditarRegra(c.ctx, c.campanha, regra.ID, ruim)

	require.Equal(t, CodigoEntradaInvalida, recusaDe(t, err).Codigo)
	atual, gerr := c.srv.Regras.Get(c.ctx, regra.ID)
	require.NoError(t, gerr)
	require.EqualValues(t, 1, atual.PlaysPerDay)
}

// A meta da grade sai das datas da REGRA (daily_play_summary), sem corte pela
// campanha: uma regra que começa antes da campanha acusa falha em dias em que a
// campanha não existia (caso real, 2026-12). A rota da tela gravava.
func TestCriarRegra_ForaDaVigenciaDaCampanhaEhRecusadaENaoGrava(t *testing.T) {
	for nome, caso := range map[string]struct {
		ini, fim string
		cita     []string
	}{
		"início antes da campanha": {"2026-01-01", "2026-06-30", []string{"01/01/2026", "01/06/2026", "início"}},
		"fim depois da campanha":   {"2026-06-01", "2026-07-15", []string{"15/07/2026", "30/06/2026", "fim"}},
		"os dois de fora":          {"2026-05-31", "2026-07-01", []string{"31/05/2026", "01/07/2026", "início", "fim"}},
	} {
		t.Run(nome, func(t *testing.T) {
			c := novoCenario(t)
			e := c.entradaRegra(c.tipoA, "08:00", "12:00", 1)
			e.Inicio, e.Fim = dia(caso.ini), dia(caso.fim)

			_, err := c.srv.CriarRegra(c.ctx, c.campanha, e)

			r := recusaDe(t, err)
			require.Equal(t, CodigoEntradaInvalida, r.Codigo)
			for _, trecho := range caso.cita {
				require.Contains(t, r.Mensagem, trecho)
			}
			require.Zero(t, c.contaRegras(t))
			c.exigeCategoria(t, "bonus") // nada recategorizado
		})
	}
}

// Os handlers montam um acoes.Servico parcial, só com o que usam: um Servico sem
// Campanhas não pode gravar regra sem conferir a vigência, nem derrubar o
// processo com nil pointer. Falha alto, como ProgramarCampanha sem Programacao.
func TestCriarRegra_SemCampanhasNoServicoFalhaSemPanicoESemGravar(t *testing.T) {
	s := &Servico{} // nem Regras: se a conferência deixasse passar, o Create estouraria
	e := EntradaRegra{
		TipoID: uuid.New(), EmissoraIDs: []uuid.UUID{uuid.New()},
		Inicio: dia("2026-06-01"), Fim: dia("2026-06-30"),
		MascaraDias: 127, HoraInicio: "08:00", HoraFim: "12:00", InsercoesPorDia: 1,
	}

	_, err := s.CriarRegra(context.Background(), uuid.New(), e)

	require.ErrorContains(t, err, "Campanhas")
	var r *Recusa
	require.False(t, errors.As(err, &r), "falta de configuração não é recusa de negócio (vira 500)")
}

func TestEditarRegra_ParaForaDaVigenciaEhRecusadaENaoGrava(t *testing.T) {
	c := novoCenario(t)
	regra, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)

	fora := c.entradaRegra(c.tipoA, "08:00", "12:00", 2)
	fora.Inicio = dia("2026-01-01")
	err = c.srv.EditarRegra(c.ctx, c.campanha, regra.ID, fora)

	r := recusaDe(t, err)
	require.Equal(t, CodigoEntradaInvalida, r.Codigo)
	require.Contains(t, r.Mensagem, "01/01/2026")
	atual, gerr := c.srv.Regras.Get(c.ctx, regra.ID)
	require.NoError(t, gerr)
	require.Equal(t, "2026-06-01", atual.StartDate.Format("2006-01-02"))
	require.EqualValues(t, 1, atual.PlaysPerDay)
}

// A regra que JÁ está fora (gravada antes desta conferência) não trava a edição
// de outro campo — o mesmo critério do MCP (conferirRegra): só a data que a
// chamada MUDA é conferida. Mexer na data exige pô-la dentro do período.
func TestEditarRegra_LegadaForaDaVigencia_SoAsDatasQueMudamSaoConferidas(t *testing.T) {
	c := novoCenario(t)
	legada := c.entradaRegra(c.tipoA, "08:00", "12:00", 1)
	legada.Inicio = dia("2026-01-01")
	regra, err := c.srv.Regras.Create(c.ctx, legada.paraCatalogo(c.campanha)) // por fora da ação
	require.NoError(t, err)

	outroCampo := legada
	outroCampo.InsercoesPorDia = 2
	require.NoError(t, c.srv.EditarRegra(c.ctx, c.campanha, regra.ID, outroCampo))

	outraDataDeFora := outroCampo
	outraDataDeFora.Inicio = dia("2026-02-01")
	require.Equal(t, CodigoEntradaInvalida, recusaDe(t, c.srv.EditarRegra(c.ctx, c.campanha, regra.ID, outraDataDeFora)).Codigo)

	corrigida := outroCampo
	corrigida.Inicio = dia("2026-06-01")
	require.NoError(t, c.srv.EditarRegra(c.ctx, c.campanha, regra.ID, corrigida))

	atual, gerr := c.srv.Regras.Get(c.ctx, regra.ID)
	require.NoError(t, gerr)
	require.Equal(t, "2026-06-01", atual.StartDate.Format("2006-01-02"))
	require.EqualValues(t, 2, atual.PlaysPerDay)
}

func TestApagarRegra_ApagaERecategorizaACampanha(t *testing.T) {
	c := novoCenario(t)
	regra, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)
	c.exigeCategoria(t, "in_slot")

	require.NoError(t, c.srv.ApagarRegra(c.ctx, c.campanha, regra.ID))

	require.Zero(t, c.contaRegras(t))
	c.exigeCategoria(t, "bonus")
}

// ───────────────────────────── ajustes do dia ─────────────────────────────

func (c *cenario) entradaAjuste(esperadas int16, ini, fim string) EntradaAjuste {
	return EntradaAjuste{
		CampanhaID: c.campanha, TipoID: c.tipoA, EmissoraID: c.emissora, Dia: dia("2026-06-10"),
		Insercoes: esperadas, HoraInicio: ini, HoraFim: fim,
	}
}

func TestDefinirAjuste_GravaERecategorizaACelulaNaHora(t *testing.T) {
	c := novoCenario(t)
	_, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)
	c.exigeCategoria(t, "in_slot")
	motivo := "feriado"
	quem := mcptest.Usuario(t, c.ctx, c.pool, "admin", true)

	e := c.entradaAjuste(0, "00:00", "23:59")
	e.Motivo = &motivo
	e.CriadoPor = &quem
	require.NoError(t, c.srv.DefinirAjuste(c.ctx, e))

	var esperadas int
	var rotulo *string
	var autor *uuid.UUID
	require.NoError(t, c.pool.QueryRow(c.ctx,
		`SELECT plays_expected, reason, created_by FROM distribution_overrides
		  WHERE campaign_id=$1 AND type_id=$2 AND station_id=$3 AND for_date='2026-06-10'`,
		c.campanha, c.tipoA, c.emissora).Scan(&esperadas, &rotulo, &autor))
	require.Equal(t, 0, esperadas)
	require.Equal(t, "feriado", *rotulo)
	require.Equal(t, quem, *autor, "a ação aceita o autor (a rota HTTP não o informa)")
	c.exigeCategoria(t, "bonus") // meta 0 → bonificação, SEM espera: é síncrono
}

func TestDefinirAjuste_ValidaComOsTextosDaRota(t *testing.T) {
	c := novoCenario(t)
	for nome, caso := range map[string]struct {
		e     EntradaAjuste
		texto string
	}{
		"início fora de HH:MM": {c.entradaAjuste(1, "8:00", "12:00"), "time_start must be HH:MM (00:00-23:59)"},
		"fim fora de HH:MM":    {c.entradaAjuste(1, "08:00", "24:00"), "time_end must be HH:MM (00:00-23:59)"},
		"fim igual ao início":  {c.entradaAjuste(1, "10:00", "10:00"), "time_end must be greater than time_start"},
		"fim antes do início":  {c.entradaAjuste(1, "12:00", "08:00"), "time_end must be greater than time_start"},
	} {
		t.Run(nome, func(t *testing.T) {
			r := recusaDe(t, c.srv.DefinirAjuste(c.ctx, caso.e))
			require.Equal(t, CodigoEntradaInvalida, r.Codigo)
			require.Equal(t, caso.texto, r.Mensagem)
		})
	}
	// Novo: meta negativa (antes caía no CHECK do banco como 500).
	r := recusaDe(t, c.srv.DefinirAjuste(c.ctx, c.entradaAjuste(-1, "08:00", "12:00")))
	require.Equal(t, CodigoEntradaInvalida, r.Codigo)
}

func TestDefinirAjuste_TipoInexistenteViraRecusa(t *testing.T) {
	c := novoCenario(t)
	e := c.entradaAjuste(1, "08:00", "12:00")
	e.TipoID = uuid.New()

	r := recusaDe(t, c.srv.DefinirAjuste(c.ctx, e))

	require.Equal(t, CodigoEntradaInvalida, r.Codigo)
	require.Contains(t, r.Mensagem, "tipo de material")
}

func TestDefinirAjuste_SemRecategorizadorSoGrava(t *testing.T) {
	c := novoCenario(t)
	c.srv.RecatCelula = nil

	require.NoError(t, c.srv.DefinirAjuste(c.ctx, c.entradaAjuste(0, "00:00", "23:59")))

	var n int
	require.NoError(t, c.pool.QueryRow(c.ctx, `SELECT count(*) FROM distribution_overrides WHERE campaign_id=$1`, c.campanha).Scan(&n))
	require.Equal(t, 1, n)
	c.exigeCategoria(t, "bonus") // intocada (já era bonus); o ponto é não panicar
}

// A recategorização do ajuste é best-effort: falhar não falha a ação, e o erro
// é registrado com a origem certa.
type recatQueFalha struct{ chamadas int }

func (r *recatQueFalha) RecategorizeForOverride(context.Context, uuid.UUID, uuid.UUID, uuid.UUID, time.Time) error {
	r.chamadas++
	return errors.New("recat caiu")
}

func TestDefinirEApagarAjuste_FalhaDaRecatEhRegistradaENaoFalhaAAcao(t *testing.T) {
	c := novoCenario(t)
	falha := &recatQueFalha{}
	c.srv.RecatCelula = falha
	antesU := testutil.ToFloat64(metrics.RecategorizeFailures.WithLabelValues("override_upsert"))
	antesD := testutil.ToFloat64(metrics.RecategorizeFailures.WithLabelValues("override_delete"))

	require.NoError(t, c.srv.DefinirAjuste(c.ctx, c.entradaAjuste(2, "08:00", "12:00")))
	require.NoError(t, c.srv.ApagarAjuste(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10")))

	require.Equal(t, 2, falha.chamadas)
	require.Equal(t, antesU+1, testutil.ToFloat64(metrics.RecategorizeFailures.WithLabelValues("override_upsert")))
	require.Equal(t, antesD+1, testutil.ToFloat64(metrics.RecategorizeFailures.WithLabelValues("override_delete")))
}

// O MCP devolve a célula recalculada, então precisa saber se a recategorização
// síncrona falhou (a ação segue sem erro, como a rota).
func TestDefinirEApagarAjusteComResultado_ReportaAFalhaDaRecat(t *testing.T) {
	c := novoCenario(t)

	r, err := c.srv.DefinirAjusteComResultado(c.ctx, c.entradaAjuste(2, "08:00", "12:00"))
	require.NoError(t, err)
	require.False(t, r.RecatFalhou, "recat ok")
	r, err = c.srv.ApagarAjusteComResultado(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10"))
	require.NoError(t, err)
	require.False(t, r.RecatFalhou)

	c.srv.RecatCelula = &recatQueFalha{}
	r, err = c.srv.DefinirAjusteComResultado(c.ctx, c.entradaAjuste(2, "08:00", "12:00"))
	require.NoError(t, err, "a falha da recat não falha a ação")
	require.True(t, r.RecatFalhou)
	r, err = c.srv.ApagarAjusteComResultado(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10"))
	require.NoError(t, err)
	require.True(t, r.RecatFalhou)

	// Recusa de entrada: nada gravado, nada a reportar.
	r, err = c.srv.DefinirAjusteComResultado(c.ctx, c.entradaAjuste(-1, "08:00", "12:00"))
	require.Error(t, err)
	require.False(t, r.RecatFalhou)

	// Sem recategorizador não há o que falhar.
	c.srv.RecatCelula = nil
	r, err = c.srv.DefinirAjusteComResultado(c.ctx, c.entradaAjuste(2, "08:00", "12:00"))
	require.NoError(t, err)
	require.False(t, r.RecatFalhou)
}

func TestApagarAjuste_ApagaERevertePraRegra(t *testing.T) {
	c := novoCenario(t)
	_, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)
	require.NoError(t, c.srv.DefinirAjuste(c.ctx, c.entradaAjuste(0, "00:00", "23:59")))
	c.exigeCategoria(t, "bonus")

	require.NoError(t, c.srv.ApagarAjuste(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10")))

	c.exigeCategoria(t, "in_slot")
}

// Revisão final: apagar o que já não existe é nao_encontrado marcado com ErrAlvoInexistente
// (a rota HTTP o mapeia para 204, como sempre; o MCP não diz "apagado" quando nada foi
// apagado) e NÃO dispara a recategorização — não há o que recategorizar.
func TestApagarAjuste_InexistenteEhNaoEncontradoSemRecat(t *testing.T) {
	c := novoCenario(t)
	recat := &recatQueFalha{}
	c.srv.RecatCelula = recat

	for nome, apagar := range map[string]func() error{
		"ApagarAjuste": func() error {
			return c.srv.ApagarAjuste(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10"))
		},
		"ApagarAjusteComResultado": func() error {
			_, err := c.srv.ApagarAjusteComResultado(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10"))
			return err
		},
	} {
		err := apagar()
		var r *Recusa
		require.ErrorAs(t, err, &r, nome)
		require.Equal(t, CodigoNaoEncontrado, r.Codigo, nome)
		require.ErrorIs(t, err, ErrAlvoInexistente, nome)
	}
	require.Zero(t, recat.chamadas, "nada apagado, nada a recategorizar")

	// Existindo, apaga uma vez; a segunda é nao_encontrado.
	c.srv.RecatCelula = nil
	require.NoError(t, c.srv.DefinirAjuste(c.ctx, c.entradaAjuste(2, "08:00", "12:00")))
	require.NoError(t, c.srv.ApagarAjuste(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10")))
	require.ErrorIs(t, c.srv.ApagarAjuste(c.ctx, c.campanha, c.tipoA, c.emissora, dia("2026-06-10")), ErrAlvoInexistente)
}

// ───────────────────────────── F3-8: defeitos da rota corrigidos na extração ─────────────────────────────

// (a) Editar/apagar uma regra exige que ela seja DA campanha informada. Antes a
// rota apagava/trocava a regra de outra campanha e recategorizava a errada.
func (c *cenario) outraCampanhaComRegra(t *testing.T) (campanha, regra uuid.UUID) {
	t.Helper()
	campanha = mcptest.Campanha(t, c.ctx, c.pool, c.cliente, "Outra campanha", "2026-06-01", "2026-06-30", c.emissora)
	regra = mcptest.Regra(t, c.ctx, c.pool, campanha, c.tipoA, c.emissora, "2026-06-01", "2026-06-30", 127, "08:00", "12:00", 1)
	return campanha, regra
}

func TestEditarRegra_DeOutraCampanhaEhNaoEncontradoESemEfeito(t *testing.T) {
	c := novoCenario(t)
	_, regraAlheia := c.outraCampanhaComRegra(t)

	err := c.srv.EditarRegra(c.ctx, c.campanha, regraAlheia, c.entradaRegra(c.tipoA, "14:00", "18:00", 9))

	require.Equal(t, CodigoNaoEncontrado, recusaDe(t, err).Codigo)
	r, gerr := c.srv.Regras.Get(c.ctx, regraAlheia)
	require.NoError(t, gerr)
	require.Equal(t, "08:00", r.TimeStart, "a regra da outra campanha ficou como estava")
	require.EqualValues(t, 1, r.PlaysPerDay)
}

func TestApagarRegra_DeOutraCampanhaEhNaoEncontradoESemEfeito(t *testing.T) {
	c := novoCenario(t)
	_, regraAlheia := c.outraCampanhaComRegra(t)

	err := c.srv.ApagarRegra(c.ctx, c.campanha, regraAlheia)

	require.Equal(t, CodigoNaoEncontrado, recusaDe(t, err).Codigo)
	_, gerr := c.srv.Regras.Get(c.ctx, regraAlheia)
	require.NoError(t, gerr, "a regra da outra campanha continua lá")
}

// Regra inexistente: EditarRegra e ApagarRegra recusam (nao_encontrado) MARCADAS
// com ErrAlvoInexistente — o handler HTTP mantém o PUT em 404 e o DELETE
// idempotente (204, como sempre) e a tool do
// MCP mostra nao_encontrado. Nenhuma recategorização é disparada nos dois casos.
func TestEditarEApagarRegra_Inexistente_NaoEncontradoSemRecat(t *testing.T) {
	c := novoCenario(t)
	disparos := 0
	c.srv.EmSegundoPlano = func(f func()) { disparos++; f() }

	err := c.srv.EditarRegra(c.ctx, c.campanha, uuid.New(), c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.Equal(t, CodigoNaoEncontrado, recusaDe(t, err).Codigo)
	require.ErrorIs(t, err, ErrAlvoInexistente, "a marca descreve o fato; quem decide 204 ou 404 é a rota")

	err = c.srv.ApagarRegra(c.ctx, c.campanha, uuid.New())
	require.Equal(t, CodigoNaoEncontrado, recusaDe(t, err).Codigo)
	require.ErrorIs(t, err, ErrAlvoInexistente)
	require.Zero(t, disparos)
}

// Regra de OUTRA campanha continua sendo 404 de verdade (F3-8a), sem a marca.
func TestApagarRegra_DeOutraCampanhaNaoTemAMarcaDeInexistente(t *testing.T) {
	c := novoCenario(t)
	_, regraAlheia := c.outraCampanhaComRegra(t)

	err := c.srv.ApagarRegra(c.ctx, c.campanha, regraAlheia)

	require.Equal(t, CodigoNaoEncontrado, recusaDe(t, err).Codigo)
	require.NotErrorIs(t, err, ErrAlvoInexistente)
}

// Recusada a ação, NENHUMA recategorização é disparada.
func TestEditarEApagarRegra_RecusadaNaoDisparaRecat(t *testing.T) {
	c := novoCenario(t)
	_, regraAlheia := c.outraCampanhaComRegra(t)
	disparos := 0
	c.srv.EmSegundoPlano = func(f func()) { disparos++; f() }

	_ = c.srv.EditarRegra(c.ctx, c.campanha, regraAlheia, c.entradaRegra(c.tipoA, "14:00", "18:00", 9))
	_ = c.srv.ApagarRegra(c.ctx, c.campanha, regraAlheia)

	require.Zero(t, disparos)
}

// (b) Trocar o TIPO da regra recategoriza também o tipo antigo: a tocada do
// material do tipo A que a regra cobria deixa de ter regra e vira bonus. Antes
// só o tipo novo era recalculado e a tocada ficava in_slot (cobrança errada por
// até 48 h, até o projrecon curar).
func TestEditarRegra_TrocaDeTipoRecategorizaOTipoAntigo(t *testing.T) {
	c := novoCenario(t)
	regra, err := c.srv.CriarRegra(c.ctx, c.campanha, c.entradaRegra(c.tipoA, "08:00", "12:00", 1))
	require.NoError(t, err)
	c.exigeCategoria(t, "in_slot")

	require.NoError(t, c.srv.EditarRegra(c.ctx, c.campanha, regra.ID, c.entradaRegra(c.tipoB, "08:00", "12:00", 1)))

	atual, gerr := c.srv.Regras.Get(c.ctx, regra.ID)
	require.NoError(t, gerr)
	require.Equal(t, c.tipoB, atual.TypeID)
	c.exigeCategoria(t, "bonus") // o tipo A ficou sem regra
}

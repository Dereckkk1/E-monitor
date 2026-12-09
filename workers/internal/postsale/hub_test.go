package postsale

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/stretchr/testify/require"
)

// O hub mostra "sistema: X" ao lado de cada valor editável. Esse X tem de ser
// o número SEM ajuste, mesmo quando o bloco volta ajustado — e os dois saem da
// MESMA chamada, para o editor nunca comparar com um cálculo de outra hora.
func TestBuildBlockWithSystem_DevolveOSistemaSemAjuste(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})

	base := BlockInput{CampaignID: seed.CampaignID, From: date(2026, 6, 1), To: date(2026, 6, 30)}
	semAjuste, sistema1, _, err := svc.buildBlockWithSystem(ctx, seed.ClientID, base)
	require.NoError(t, err)
	require.False(t, semAjuste.KPIs.Overridden)
	require.Equal(t, sistema1, semAjuste.KPIs, "sem ajuste, o sistema É o bloco")

	valor := sistema1.ValorEntregue + 1000
	comAjuste := base
	comAjuste.KPIOverrides = KPIOverrides{ValorEntregue: &valor}
	ajustado, sistema2, _, err := svc.buildBlockWithSystem(ctx, seed.ClientID, comAjuste)
	require.NoError(t, err)
	require.True(t, ajustado.KPIs.Overridden)
	require.Equal(t, valor, ajustado.KPIs.ValorEntregue)
	require.Equal(t, sistema1, sistema2, "o ajuste não pode vazar para o sistema")
	require.False(t, sistema2.Overridden)
}

// A janela do período é o DIA CIVIL de São Paulo nas duas pontas. O pós-venda
// do E-monitor lia as DATE como meia-noite UTC e terminava a janela às 21h de SP
// do PENÚLTIMO dia (F-129, corrigido em 2026-11-23 em buildCSVs); a janela certa
// é esta, usada pelo .zip e pela porta do hub.
func TestSaoPauloWindow_CobreODiaCivilInteiro(t *testing.T) {
	start, end := saoPauloWindow(date(2026, 6, 1), date(2026, 6, 5))
	require.Equal(t, time.Date(2026, 6, 1, 3, 0, 0, 0, time.UTC), start.UTC())
	// O SQL compara com <=, e o Postgres guarda microssegundo: o último
	// instante representável do dia 05 em São Paulo.
	require.Equal(t, time.Date(2026, 6, 6, 2, 59, 59, 999999000, time.UTC), end.UTC())
}

func TestPeriodCSV_DetalhadoPegaAsUltimasHorasDoUltimoDia(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})

	linhas := func() int {
		csv, err := svc.PeriodCSV(ctx, seed.ClientID, seed.CampaignID,
			date(2026, 6, 1), date(2026, 6, 5), CSVDetailed)
		require.NoError(t, err)
		return strings.Count(string(csv), "\n")
	}
	antes := linhas()

	// 06/06 02:00 UTC = 05/06 23:00 em São Paulo → DENTRO do período.
	seedDetection(t, ctx, pool, seed, seed.Exata, "bonus", 6, 2)
	require.Equal(t, antes+1, linhas(),
		"a tocada das 23h do último dia (hora de SP) entra")

	// 01/06 02:00 UTC = 31/05 23:00 em São Paulo → FORA do período. Asserção
	// separada: numa janela UTC crua as duas se compensariam (uma sai, outra
	// entra) e o total ficaria igual.
	seedDetection(t, ctx, pool, seed, seed.Exata, "bonus", 1, 2)
	require.Equal(t, antes+1, linhas(),
		"a tocada das 23h da véspera do início não entra")
}

func TestPeriodCSV_ConsolidadoSaiComCabecalho(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})

	consolidado := func() []byte {
		csv, err := svc.PeriodCSV(ctx, seed.ClientID, seed.CampaignID,
			date(2026, 6, 1), date(2026, 6, 5), CSVConsolidated)
		require.NoError(t, err)
		return csv
	}
	antes := consolidado()
	require.Greater(t, strings.Count(string(antes), "\n"), 1, "cabeçalho + ao menos uma linha")

	// 06/06 02:00 UTC = 05/06 23:00 em SP → DENTRO do período. Numa janela UTC
	// crua (que acaba em 05/06 00:00 UTC) ela ficaria de fora e o CSV não mudaria.
	seedDetection(t, ctx, pool, seed, seed.Exata, "bonus", 6, 2)
	require.NotEqual(t, string(antes), string(consolidado()),
		"a tocada das 23h do último dia (hora de SP) tem de entrar no consolidado")
}

func TestPeriodCSV_PeriodoForaDaCampanhaEhRecusado(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool) // campanha 2026-06-01..2026-06-30
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})

	_, err := svc.PeriodCSV(ctx, seed.ClientID, seed.CampaignID,
		date(2026, 5, 31), date(2026, 6, 5), CSVDetailed)
	require.ErrorIs(t, err, ErrPeriodOutOfRange)
	_, err = svc.PeriodCSV(ctx, seed.ClientID, seed.CampaignID,
		date(2026, 6, 1), date(2026, 7, 1), CSVConsolidated)
	require.ErrorIs(t, err, ErrPeriodOutOfRange)
	_, err = svc.HubBlock(ctx, seed.ClientID, BlockInput{
		CampaignID: seed.CampaignID, From: date(2026, 5, 31), To: date(2026, 6, 30)})
	require.ErrorIs(t, err, ErrPeriodOutOfRange)
}

func TestPeriodCSV_KindDesconhecidoEhErro(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})

	_, err := svc.PeriodCSV(ctx, seed.ClientID, seed.CampaignID,
		date(2026, 6, 1), date(2026, 6, 5), CSVKind(99))
	require.Error(t, err)
}

func TestPeriodCSV_CampanhaDeOutroClienteEhNotFound(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})

	_, err := svc.PeriodCSV(ctx, uuid.New(), seed.CampaignID,
		date(2026, 6, 1), date(2026, 6, 30), CSVDetailed)
	require.ErrorIs(t, err, ErrNotFound)
	_, err = svc.PeriodCSV(ctx, seed.ClientID, uuid.New(),
		date(2026, 6, 1), date(2026, 6, 30), CSVConsolidated)
	require.ErrorIs(t, err, ErrNotFound)
	// Cliente errado E período fora da campanha: a guarda do dono vem antes da
	// do período, senão o 400 vazaria que a campanha existe.
	_, err = svc.PeriodCSV(ctx, uuid.New(), seed.CampaignID,
		date(2026, 5, 1), date(2026, 5, 2), CSVDetailed)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestHubBlock_DevolveBlocoSistemaEEmissorasComCoordenada(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})
	_, err := pool.Exec(ctx,
		`UPDATE stations SET latitude = -28.262, longitude = -52.408 WHERE id = $1`, seed.Acima)
	require.NoError(t, err)

	res, err := svc.HubBlock(ctx, seed.ClientID, BlockInput{
		CampaignID: seed.CampaignID, From: date(2026, 6, 1), To: date(2026, 6, 30),
	})
	require.NoError(t, err)
	require.Len(t, res.Block.CheckingRows, 2, "excedente + déficit, como no pós-venda daqui")
	require.Equal(t, res.System, res.Block.KPIs)

	require.Len(t, res.Stations, 3, "as três emissoras do período")
	var comCoordenada int
	for _, p := range res.Stations {
		if p.Lat != nil {
			comCoordenada++
			require.InDelta(t, -28.262, *p.Lat, 1e-6)
			require.InDelta(t, -52.408, *p.Lng, 1e-6)
		}
	}
	require.Equal(t, 1, comCoordenada, "sem geocodificação = nil, nunca (0,0)")
	require.Equal(t, len(res.Block.CheckingRows)+res.Block.ConformingCount, len(res.Stations),
		"mesmo universo do Checking")

	vazio, err := svc.HubBlock(ctx, seed.ClientID, BlockInput{
		CampaignID: seed.CampaignID, From: date(2026, 6, 10), To: date(2026, 6, 20),
	})
	require.NoError(t, err)
	require.NotNil(t, vazio.Stations, "JSON [] e não null")
	require.Empty(t, vazio.Stations)
}

func TestHubBlock_CampanhaDeOutroClienteOuInexistenteEhNotFound(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})
	per := BlockInput{CampaignID: seed.CampaignID, From: date(2026, 6, 1), To: date(2026, 6, 30)}

	_, err := svc.HubBlock(ctx, uuid.New(), per)
	require.ErrorIs(t, err, ErrNotFound)

	per.CampaignID = uuid.New()
	_, err = svc.HubBlock(ctx, seed.ClientID, per)
	require.ErrorIs(t, err, ErrNotFound)
}

// F-129 (corrigido em 2026-11-23): o .zip do pós-venda do E-monitor monta os CSVs
// em buildCSVs com o bloco como o publish o entrega — DATE lida como meia-noite
// UTC. A janela tem de ser o dia civil de São Paulo, igual à dos KPIs do mesmo
// documento. Cada asserção vem logo após o seu seed: um total líquido único
// esconderia o bug (uma tocada entra, outra sai, e o número fica igual).
func TestBuildCSVs_JanelaEhODiaCivilDeSaoPaulo(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})
	b := BlockRow{CampaignID: seed.CampaignID, From: date(2026, 6, 1), To: date(2026, 6, 5)}

	csvs := func() (string, string) {
		cons, det, err := svc.buildCSVs(ctx, b)
		require.NoError(t, err)
		return string(cons), string(det)
	}
	cons0, det0 := csvs()
	antes := strings.Count(det0, "\n")

	// 05/06 15:00 UTC = 05/06 12:00 em SP: o ÚLTIMO dia, que o bug perdia.
	seedDetection(t, ctx, pool, seed, seed.Exata, "bonus", 5, 15)
	cons1, det1 := csvs()
	require.Equal(t, antes+1, strings.Count(det1, "\n"), "a tocada do meio-dia do último dia entra no detalhado")
	require.NotEqual(t, cons0, cons1, "a tocada do último dia entra no consolidado")

	// 06/06 02:00 UTC = 05/06 23:00 em SP: ainda dentro.
	seedDetection(t, ctx, pool, seed, seed.Exata, "bonus", 6, 2)
	cons2, det2 := csvs()
	require.Equal(t, antes+2, strings.Count(det2, "\n"), "a tocada das 23h do último dia (hora de SP) entra no detalhado")
	require.NotEqual(t, cons1, cons2, "a tocada das 23h do último dia entra no consolidado")

	// 01/06 02:00 UTC = 31/05 23:00 em SP: a véspera, FORA.
	seedDetection(t, ctx, pool, seed, seed.Exata, "bonus", 1, 2)
	cons3, det3 := csvs()
	require.Equal(t, antes+2, strings.Count(det3, "\n"), "a tocada das 23h da véspera não entra no detalhado")
	require.Equal(t, cons2, cons3, "a tocada da véspera não entra no consolidado")
}

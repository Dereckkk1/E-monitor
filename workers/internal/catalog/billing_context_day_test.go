package catalog

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/categorizer"
)

func dataCob(s string) time.Time { t, _ := time.Parse("2006-01-02", s); return t }

// Cenário: campanha de dezembro/2026; emissora est; tipo tipo; spot "Verão"
// vinculado em 30/11 12h (SP) com fingerprint pronta em 29/11.
type cenarioCob struct {
	cmp       categorizer.Campaign
	est, tipo uuid.UUID
	campEst   []uuid.UUID // campaigns.target_stations
	verao     billingLink
}

func novoCenarioCob() cenarioCob {
	est, tipo := uuid.New(), uuid.New()
	pronta := time.Date(2026, 11, 29, 15, 0, 0, 0, time.UTC)
	tp := tipo
	return cenarioCob{
		cmp: categorizer.Campaign{StartDate: dataCob("2026-12-01"), EndDate: dataCob("2026-12-31")},
		est: est, tipo: tipo, campEst: []uuid.UUID{est},
		verao: billingLink{materialID: uuid.New(), title: "Verão", typeID: &tp, stations: []uuid.UUID{est},
			addedAt: time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC), fingerprintReady: true, fingerprintAt: &pronta},
	}
}

func (c cenarioCob) regra(ini, fim string, mascara int16, de, ate string, mats ...uuid.UUID) billingRule {
	if mats == nil {
		mats = []uuid.UUID{}
	}
	return billingRule{typeID: c.tipo, stationIDs: []uuid.UUID{c.est},
		rule:  categorizer.Rule{StartDate: dataCob(ini), EndDate: dataCob(fim), WeekdayMask: mascara, MaterialIDs: mats},
		start: de, end: ate}
}

func TestBillingDay_RegraGeralComSpotVinculado(t *testing.T) {
	c := novoCenarioCob()
	got := billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo,
		[]billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}, nil, []billingLink{c.verao})
	require.Equal(t, BillingDay{
		Day: "2026-12-14", HasMaterial: true,
		Materials: []BillingMaterial{{ID: c.verao.materialID, Title: "Verão"}},
		Slots:     []BillingSlot{{Start: "06:00", End: "12:00"}},
	}, got)
}

// R4: vinculado às 14h do próprio dia não conta naquele dia (caso EDP); às 23h da véspera, conta.
func TestBillingDay_VinculadoNoMeioDoDiaNaoConta(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	tarde := c.verao
	tarde.addedAt = time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC) // 14h em SP
	require.False(t, billingDay("2026-12-10", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{tarde}).HasMaterial)
	require.True(t, billingDay("2026-12-11", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{tarde}).HasMaterial)
	vespera := c.verao
	vespera.addedAt = time.Date(2026, 12, 10, 2, 0, 0, 0, time.UTC) // 23h do dia 9 em SP
	require.True(t, billingDay("2026-12-10", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{vespera}).HasMaterial)
}

// Divergência 1 do plano: sem fingerprint pronta antes do dia, o E-monitor não detecta — não é da rádio.
func TestBillingDay_FingerprintPendenteOuDoMeioDoDiaNaoConta(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	pendente := c.verao
	pendente.fingerprintReady = false
	require.False(t, billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{pendente}).HasMaterial)
	meioDia := c.verao
	t15 := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	meioDia.fingerprintAt = &t15
	require.False(t, billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{meioDia}).HasMaterial)
	require.True(t, billingDay("2026-12-15", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{meioDia}).HasMaterial)
}

func TestBillingDay_OutraEmissoraOuOutroTipoNaoConta(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	outraEst := c.verao
	outraEst.stations = []uuid.UUID{uuid.New()}
	outroTipo := c.verao
	tp := uuid.New()
	outroTipo.typeID = &tp
	semTipo := c.verao
	semTipo.typeID = nil
	got := billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{outraEst, outroTipo, semTipo})
	require.False(t, got.HasMaterial)
	require.Equal(t, []BillingMaterial{}, got.Materials)
	require.Equal(t, []BillingSlot{{Start: "06:00", End: "12:00"}}, got.Slots, "a faixa do dia sai mesmo sem spot")
}

func TestBillingDay_AjusteDoDiaSubstituiAsFaixas(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	got := billingDay("2026-12-12", c.cmp, c.campEst, c.est, c.tipo, regras, &billingOverride{plays: 3, start: "06:00", end: "24:00"}, []billingLink{c.verao})
	require.True(t, got.HasMaterial)
	require.Equal(t, []BillingSlot{{Start: "06:00", End: "24:00"}}, got.Slots, "24:00 sai como gravado")
}

func TestBillingDay_FaixasOrdenadasSemRepetir(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{
		c.regra("2026-12-01", "2026-12-31", 0b1111111, "18:00", "24:00"),
		c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00"),
		c.regra("2026-12-10", "2026-12-20", 0b1111111, "06:00", "12:00"),
	}
	got := billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{c.verao})
	require.Equal(t, []BillingSlot{{Start: "06:00", End: "12:00"}, {Start: "18:00", End: "24:00"}}, got.Slots)
}

func TestBillingDay_ForaDoPeriodoOuDaMascara(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b0000001, "06:00", "12:00")} // só domingo
	fora := billingDay("2027-01-02", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{c.verao})
	require.Equal(t, BillingDay{Day: "2027-01-02", Materials: []BillingMaterial{}, Slots: []BillingSlot{}}, fora)
	segunda := billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{c.verao})
	require.False(t, segunda.HasMaterial)
	require.Equal(t, []BillingSlot{}, segunda.Slots)
}

// Carve-out: "Natal" só vale de 20 a 25/12 na faixa dele; o "Verão" segue a regra geral.
func TestBillingDay_CarveOut(t *testing.T) {
	c := novoCenarioCob()
	natal := c.verao
	natal.materialID, natal.title = uuid.New(), "Natal"
	regras := []billingRule{
		c.regra("2026-12-01", "2026-12-31", 0b1111111, "08:00", "20:00"),
		c.regra("2026-12-20", "2026-12-25", 0b1111111, "06:00", "09:00", natal.materialID),
	}
	dia15 := billingDay("2026-12-15", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{c.verao, natal})
	require.Equal(t, []BillingMaterial{{ID: c.verao.materialID, Title: "Verão"}}, dia15.Materials, "Natal fora do período dele é out_date")
	require.Equal(t, []BillingSlot{{Start: "08:00", End: "20:00"}}, dia15.Slots)
	dia21 := billingDay("2026-12-21", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{c.verao, natal})
	require.Equal(t, []BillingMaterial{{ID: natal.materialID, Title: "Natal"}, {ID: c.verao.materialID, Title: "Verão"}}, dia21.Materials)
	require.Equal(t, []BillingSlot{{Start: "06:00", End: "09:00"}, {Start: "08:00", End: "20:00"}}, dia21.Slots)
}

func TestHubCampaignState(t *testing.T) {
	hoje := dataCob("2026-12-16")
	require.Equal(t, "cancelled", hubCampaignState("cancelada", dataCob("2026-12-31"), hoje))
	require.Equal(t, "ended", hubCampaignState("concluida", dataCob("2026-12-15"), hoje))
	require.Equal(t, "active", hubCampaignState("ativa", dataCob("2026-12-16"), hoje))
	require.Equal(t, "active", hubCampaignState("programada", dataCob("2027-01-31"), hoje))
}

// Emissora tirada de campaigns.target_stations: o worker não escuta a campanha nela,
// então não há spot a cobrar — mas a faixa do dia sai como sempre.
func TestBillingDay_EmissoraForaDaCampanhaNaoTemMaterial(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	got := billingDay("2026-12-14", c.cmp, []uuid.UUID{uuid.New()}, c.est, c.tipo, regras, nil, []billingLink{c.verao})
	require.False(t, got.HasMaterial)
	require.Equal(t, []BillingMaterial{}, got.Materials)
	require.Equal(t, []BillingSlot{{Start: "06:00", End: "12:00"}}, got.Slots)
	semLista := billingDay("2026-12-14", c.cmp, nil, c.est, c.tipo, regras, nil, []billingLink{c.verao})
	require.False(t, semLista.HasMaterial)
}

// Ajuste com cota 0: não há o que cobrar — nem spot, nem faixa.
func TestBillingDay_AjusteComCotaZeroNaoCobra(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	got := billingDay("2026-12-12", c.cmp, c.campEst, c.est, c.tipo, regras, &billingOverride{plays: 0, start: "06:00", end: "12:00"}, []billingLink{c.verao})
	require.Equal(t, BillingDay{Day: "2026-12-12", Materials: []BillingMaterial{}, Slots: []BillingSlot{}}, got)
}

// C4: o carve-out é julgado pelas regras que NOMEIAM o material. Natal só vale aos domingos
// (20–25/12); o Réveillon vale todo dia no mesmo período. Segunda 21: o Natal não pode
// pegar carona na regra do Réveillon.
func TestBillingDay_CarveOutNaoUsaRegraDeOutroMaterial(t *testing.T) {
	c := novoCenarioCob()
	natal, reveillon := c.verao, c.verao
	natal.materialID, natal.title = uuid.New(), "Natal"
	reveillon.materialID, reveillon.title = uuid.New(), "Réveillon"
	regras := []billingRule{
		c.regra("2026-12-20", "2026-12-25", 0b0000001, "06:00", "09:00", natal.materialID),
		c.regra("2026-12-20", "2026-12-25", 0b1111111, "10:00", "12:00", reveillon.materialID),
	}
	got := billingDay("2026-12-21", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{natal, reveillon})
	require.Equal(t, []BillingMaterial{{ID: reveillon.materialID, Title: "Réveillon"}}, got.Materials)
}

// B7: ajuste num dia SEM regra: o spot conta e a faixa é a do ajuste.
func TestBillingDay_AjusteNumDiaSemRegra(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b0000001, "06:00", "12:00")} // só domingo
	got := billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo, regras, &billingOverride{plays: 2, start: "14:00", end: "16:00"}, []billingLink{c.verao})
	require.True(t, got.HasMaterial)
	require.Equal(t, []BillingSlot{{Start: "14:00", End: "16:00"}}, got.Slots)
}

// B1: vinculado exatamente à meia-noite de SP do dia já existia quando o dia começou.
func TestBillingDay_VinculadoNaMeiaNoiteConta(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	l := c.verao
	l.addedAt = time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) // 00:00 em SP
	require.True(t, billingDay("2026-12-10", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{l}).HasMaterial)
}

// B3: fingerprint pronta sem data (legado) conta.
func TestBillingDay_FingerprintProntaSemDataConta(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	l := c.verao
	l.fingerprintAt = nil
	require.True(t, billingDay("2026-12-14", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{l}).HasMaterial)
}

// B6: regra que passa do fim da campanha: o dia depois do fim não mostra faixa.
func TestBillingDay_RegraAlemDoFimDaCampanha(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2027-01-10", 0b1111111, "06:00", "12:00")}
	depois := billingDay("2027-01-02", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{c.verao})
	require.Equal(t, BillingDay{Day: "2027-01-02", Materials: []BillingMaterial{}, Slots: []BillingSlot{}}, depois)
	require.True(t, billingDay("2026-12-31", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{c.verao}).HasMaterial, "o último dia conta")
}

// Fronteira da fingerprint: gerada à meia-noite em ponto de SP já valia (como o vínculo);
// um segundo depois, não.
func TestBillingDay_FingerprintNaMeiaNoite(t *testing.T) {
	c := novoCenarioCob()
	regras := []billingRule{c.regra("2026-12-01", "2026-12-31", 0b1111111, "06:00", "12:00")}
	exata := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC) // 00:00 em SP
	depois := exata.Add(time.Second)
	l := c.verao
	l.fingerprintAt = &exata
	require.True(t, billingDay("2026-12-10", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{l}).HasMaterial)
	l.fingerprintAt = &depois
	require.False(t, billingDay("2026-12-10", c.cmp, c.campEst, c.est, c.tipo, regras, nil, []billingLink{l}).HasMaterial)
}

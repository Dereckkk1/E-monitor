package catalog

import (
	"encoding/json"
	"errors"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// O contrato do failure_status.replace (Sugestão #44, spec do hub §4.2). Sem banco.

const (
	hfsCampTexto = "dddddddd-0000-4000-8000-000000000004"
	hfsEstATexto = "aaaaaaaa-0000-4000-8000-000000000001"
	hfsEstBTexto = "bbbbbbbb-0000-4000-8000-000000000002"
	hfsTipoTexto = "cccccccc-0000-4000-8000-000000000003"
)

// hfsAgora: o relógio daqui nos testes do contrato — uma hora depois do
// snapshot_at da fotografia válida.
var hfsAgora = time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)

// hfsFotoValida é a fotografia do CONTRATO com as cinco situações, como mapa para
// cada caso de recusa estragar um campo só.
func hfsFotoValida() map[string]any {
	dia := func(est, d, sit string, falhas, pagas int, pagoEm []any, resto any) map[string]any {
		return map[string]any{"station_id": est, "type_id": hfsTipoTexto, "day": d, "situation": sit,
			"failures": falhas, "paid": pagas, "paid_on": pagoEm, "remainder": resto}
	}
	return map[string]any{
		"campaign_id": hfsCampTexto, "snapshot_at": "2026-12-16T13:00:00.000Z", "computed_until": "2026-12-15",
		"days": []any{
			dia(hfsEstATexto, "2026-11-24", "bonificada", 2, 2, []any{"2026-11-26", "2026-11-26"}, nil),
			dia(hfsEstATexto, "2026-11-25", "parcial", 2, 1, []any{"2026-11-27"}, "falhou"),
			dia(hfsEstBTexto, "2026-11-24", "em_verificacao", 1, 0, []any{}, nil),
			dia(hfsEstBTexto, "2026-11-26", "falhou", 1, 0, []any{}, nil),
			dia(hfsEstBTexto, "2026-11-27", "alinhado", 3, 0, []any{}, nil),
		},
	}
}

func hfsDiaDe(f map[string]any, i int) map[string]any { return f["days"].([]any)[i].(map[string]any) }

func hfsJSON(t *testing.T, f map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(f)
	require.NoError(t, err)
	return b
}

func TestParseHubFailureSnapshot_AceitaOContrato(t *testing.T) {
	s, err := ParseHubFailureSnapshot(hfsJSON(t, hfsFotoValida()), hfsAgora)
	require.NoError(t, err)
	require.Equal(t, uuid.MustParse(hfsCampTexto), s.CampaignID)
	require.True(t, time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC).Equal(s.SnapshotAt))
	require.NotNil(t, s.ComputedUntil)
	require.Equal(t, "2026-12-15", s.ComputedUntil.Format(time.DateOnly))
	require.Len(t, s.Days, 5)

	b := s.Days[0]
	require.Equal(t, uuid.MustParse(hfsEstATexto), b.StationID)
	require.Equal(t, uuid.MustParse(hfsTipoTexto), b.TypeID)
	require.Equal(t, "2026-11-24", b.Day.Format(time.DateOnly))
	require.Equal(t, SituacaoBonificada, b.Situation)
	require.Equal(t, 2, b.Failures)
	require.Equal(t, 2, b.Paid)
	require.Len(t, b.PaidOn, 2)
	require.Equal(t, "2026-11-26", b.PaidOn[1].Format(time.DateOnly))
	require.Nil(t, b.Remainder)

	p := s.Days[1]
	require.Equal(t, SituacaoParcial, p.Situation)
	require.NotNil(t, p.Remainder)
	require.Equal(t, SituacaoFalhou, *p.Remainder)

	require.NotNil(t, s.Days[2].PaidOn, "paid_on vazio é slice vazio, não nil")
	require.Empty(t, s.Days[2].PaidOn)
}

func TestParseHubFailureSnapshot_DiasVazioEComputedUntilNulo(t *testing.T) {
	f := hfsFotoValida()
	f["days"] = []any{}
	f["computed_until"] = nil
	s, err := ParseHubFailureSnapshot(hfsJSON(t, f), hfsAgora)
	require.NoError(t, err)
	require.NotNil(t, s.Days)
	require.Empty(t, s.Days, "days vazio = apagar a fotografia")
	require.Nil(t, s.ComputedUntil)
}

// snapshot_at no futuro congelaria a campanha: toda fotografia sincera seguinte
// seria "mais velha" até o relógio daqui alcançá-lo. Tolerância de 10 min para a
// diferença normal entre os relógios do hub e daqui.
func TestParseHubFailureSnapshot_RelogioAdiantado(t *testing.T) {
	em := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC) // o snapshot_at da fotografia válida

	_, err := ParseHubFailureSnapshot(hfsJSON(t, hfsFotoValida()), em.Add(-ToleranciaRelogioHub))
	require.NoError(t, err, "exatamente 10 min à frente ainda passa")

	_, err = ParseHubFailureSnapshot(hfsJSON(t, hfsFotoValida()), em.Add(-ToleranciaRelogioHub-time.Millisecond))
	require.Error(t, err)
	require.True(t, errors.Is(err, ErrInvalidHubFailureSnapshot), "%v", err)

	f := hfsFotoValida()
	f["snapshot_at"] = "2026-12-16T10:09:00-03:00" // 13:09Z, com fuso: compara o instante
	_, err = ParseHubFailureSnapshot(hfsJSON(t, f), em)
	require.NoError(t, err)
	f["snapshot_at"] = "2026-12-16T10:11:00-03:00" // 13:11Z
	_, err = ParseHubFailureSnapshot(hfsJSON(t, f), em)
	require.True(t, errors.Is(err, ErrInvalidHubFailureSnapshot), "%v", err)
}

func TestParseHubFailureSnapshot_FailuresNoTetoPassa(t *testing.T) {
	f := hfsFotoValida()
	hfsDiaDe(f, 3)["failures"] = MaxFalhasPorDia
	s, err := ParseHubFailureSnapshot(hfsJSON(t, f), hfsAgora)
	require.NoError(t, err)
	require.Equal(t, MaxFalhasPorDia, s.Days[3].Failures)
}

func TestParseHubFailureSnapshot_CamposDesconhecidosSaoTolerados(t *testing.T) {
	// O outbox do hub põe eventId/emitidoEm ao lado do payload no post_sale.upsert;
	// se fizer o mesmo aqui, não é motivo para recusar.
	f := hfsFotoValida()
	f["eventId"] = "x"
	f["emitidoEm"] = "2026-12-16T13:00:00.000Z"
	_, err := ParseHubFailureSnapshot(hfsJSON(t, f), hfsAgora)
	require.NoError(t, err)
}

func TestParseHubFailureSnapshot_RecusaOQueFereOContrato(t *testing.T) {
	casos := map[string]func(f map[string]any){
		"campaign_id ausente":        func(f map[string]any) { delete(f, "campaign_id") },
		"campaign_id não é uuid":     func(f map[string]any) { f["campaign_id"] = "EH-AB12CD" },
		"snapshot_at ausente":        func(f map[string]any) { delete(f, "snapshot_at") },
		"snapshot_at sem fuso":       func(f map[string]any) { f["snapshot_at"] = "2026-12-16 13:00" },
		"computed_until torto":       func(f map[string]any) { f["computed_until"] = "15/12/2026" },
		"days ausente":               func(f map[string]any) { delete(f, "days") },
		"days nulo":                  func(f map[string]any) { f["days"] = nil },
		"station_id não é uuid":      func(f map[string]any) { hfsDiaDe(f, 0)["station_id"] = "marazul" },
		"type_id ausente":            func(f map[string]any) { delete(hfsDiaDe(f, 0), "type_id") },
		"day torto":                  func(f map[string]any) { hfsDiaDe(f, 0)["day"] = "2026-11-4" },
		"situation antiga (cobrada)": func(f map[string]any) { hfsDiaDe(f, 3)["situation"] = "cobrada" },
		"situation ausente":          func(f map[string]any) { delete(hfsDiaDe(f, 3), "situation") },
		"failures zero":              func(f map[string]any) { hfsDiaDe(f, 2)["failures"] = 0 },
		"failures fracionário":       func(f map[string]any) { hfsDiaDe(f, 2)["failures"] = 1.5 },
		"paid ausente":               func(f map[string]any) { delete(hfsDiaDe(f, 2), "paid") },
		"paid negativo":              func(f map[string]any) { hfsDiaDe(f, 2)["paid"] = -1 },
		"paid maior que failures": func(f map[string]any) {
			d := hfsDiaDe(f, 0)
			d["paid"] = 3
			d["paid_on"] = []any{"2026-11-25", "2026-11-26", "2026-11-27"}
		},
		"paid_on ausente":         func(f map[string]any) { delete(hfsDiaDe(f, 2), "paid_on") },
		"paid_on com menos datas": func(f map[string]any) { hfsDiaDe(f, 0)["paid_on"] = []any{"2026-11-26"} },
		"paid_on no próprio dia":  func(f map[string]any) { hfsDiaDe(f, 0)["paid_on"] = []any{"2026-11-24", "2026-11-26"} },
		"paid_on antes do dia":    func(f map[string]any) { hfsDiaDe(f, 1)["paid_on"] = []any{"2026-11-20"} },
		"paid_on fora de ordem":   func(f map[string]any) { hfsDiaDe(f, 0)["paid_on"] = []any{"2026-11-27", "2026-11-26"} },
		"paid_on com data torta":  func(f map[string]any) { hfsDiaDe(f, 1)["paid_on"] = []any{"27/11"} },
		"bonificada sem pagar tudo": func(f map[string]any) {
			d := hfsDiaDe(f, 0)
			d["paid"] = 1
			d["paid_on"] = []any{"2026-11-26"}
		},
		"parcial pagando tudo": func(f map[string]any) {
			d := hfsDiaDe(f, 1)
			d["paid"] = 2
			d["paid_on"] = []any{"2026-11-27", "2026-11-28"}
		},
		"parcial sem pagar nada": func(f map[string]any) {
			d := hfsDiaDe(f, 1)
			d["paid"] = 0
			d["paid_on"] = []any{}
		},
		"parcial sem remainder":     func(f map[string]any) { hfsDiaDe(f, 1)["remainder"] = nil },
		"remainder desconhecido":    func(f map[string]any) { hfsDiaDe(f, 1)["remainder"] = "nao-vai-compensar" },
		"remainder fora de parcial": func(f map[string]any) { hfsDiaDe(f, 3)["remainder"] = "alinhado" },
		"em_verificacao com pagamento": func(f map[string]any) {
			d := hfsDiaDe(f, 2)
			d["paid"] = 1
			d["paid_on"] = []any{"2026-11-25"}
		},
		"falhou com pagamento": func(f map[string]any) {
			d := hfsDiaDe(f, 3)
			d["paid"] = 1
			d["paid_on"] = []any{"2026-11-27"}
		},
		"dia repetido": func(f map[string]any) { f["days"] = append(f["days"].([]any), hfsDiaDe(f, 0)) },
		// O teto (MaxFalhasPorDia). Acima de 2^31 o int32() do Replace virava
		// negativo (500 e DLQ no hub); 2^32+1 virava 1 e gravava calado.
		"failures acima do teto": func(f map[string]any) { hfsDiaDe(f, 3)["failures"] = MaxFalhasPorDia + 1 },
		"failures 2^31":          func(f map[string]any) { hfsDiaDe(f, 3)["failures"] = int64(1) << 31 },
		"failures 2^32+1":        func(f map[string]any) { hfsDiaDe(f, 3)["failures"] = int64(1)<<32 + 1 },
		"failures além do int64": func(f map[string]any) { hfsDiaDe(f, 3)["failures"] = json.Number("18446744073709551617") },
		"paid 2^32+1": func(f map[string]any) {
			d := hfsDiaDe(f, 0)
			d["paid"] = int64(1)<<32 + 1
		},
	}
	nomes := make([]string, 0, len(casos))
	for n := range casos {
		nomes = append(nomes, n)
	}
	sort.Strings(nomes)
	for _, nome := range nomes {
		f := hfsFotoValida()
		casos[nome](f)
		_, err := ParseHubFailureSnapshot(hfsJSON(t, f), hfsAgora)
		require.Error(t, err, nome)
		require.True(t, errors.Is(err, ErrInvalidHubFailureSnapshot), "%s: %v", nome, err)
	}

	for nome, cru := range map[string][]byte{"json torto": []byte(`{`), "texto": []byte(`"texto"`), "vazio": nil} {
		_, err := ParseHubFailureSnapshot(cru, hfsAgora)
		require.True(t, errors.Is(err, ErrInvalidHubFailureSnapshot), "%s: %v", nome, err)
	}
}

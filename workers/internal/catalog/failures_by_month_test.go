package catalog

import (
	"encoding/json"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// TestCampaignFailures_ByMonth_CompensaDepois semeia: dia A (5 dias atrás)
// com regra de 2 e nenhuma tocada (déficit 2, tudo "não tocou"); dia B (3 dias
// atrás) com regra de 1, 1 no horário e 1 bônus. O bônus de B paga UMA falha
// de A (D3: posterior, o mesmo tipo).
func TestCampaignFailures_ByMonth_CompensaDepois(t *testing.T) {
	ctx, pool := newTestDB(t)
	diaA, diaB := "2026-11-03", "2026-11-05"

	client := insSeedClient(t, ctx, pool, "FM-Compensa")
	camp := insSeedCampaign(t, ctx, pool, client, "2026-11-01", "2026-11-30")
	typeID, matID := insSeedTypeAndMaterial(t, ctx, pool, client, "FM-Compensa")
	st := insSeedStation(t, ctx, pool, "FM-Compensa", 1000, 60, 40, 20, 50, 30, 30, 50, 20)
	if _, err := pool.Exec(ctx,
		`UPDATE stations SET city = 'Cidadela', state = 'MG', frequency_mhz = 99.9 WHERE id = $1`, st); err != nil {
		t.Fatalf("station: %v", err)
	}

	insSeedDistributionRule(t, ctx, pool, camp, typeID, st, diaA, diaA, 0b1111111, "08:00", "20:00", 2)
	insSeedDistributionRule(t, ctx, pool, camp, typeID, st, diaB, diaB, 0b1111111, "08:00", "20:00", 1)
	insSeedDetection(t, ctx, pool, camp, matID, st, "out_slot", diaA)
	insSeedDetection(t, ctx, pool, camp, matID, st, "in_slot", diaB)
	insSeedDetection(t, ctx, pool, camp, matID, st, "bonus", diaB)

	res, err := NewCampaignFailures(pool).ByMonth(ctx, camp)
	if err != nil {
		t.Fatalf("ByMonth: %v", err)
	}
	if res.Campaign.ID != camp || res.Campaign.ClientID != client {
		t.Fatalf("campaign = %+v", res.Campaign)
	}
	if res.Campaign.State != "ended" {
		t.Fatalf("state = %q; want ended", res.Campaign.State)
	}
	if len(res.Months) != 1 || res.Months[0].Month != "2026-11" || len(res.Months[0].Stations) != 1 {
		t.Fatalf("months = %+v", res.Months)
	}
	s := res.Months[0].Stations[0]
	if s.Station.ID != st || s.Station.Name != "FM-Compensa" || s.Station.City != "Cidadela" || s.Station.State != "MG" {
		t.Fatalf("station = %+v", s.Station)
	}
	if s.Station.Dial != "99.9 FM" {
		t.Fatalf("dial = %q; want 99.9 FM", s.Station.Dial)
	}
	if len(s.Types) != 1 {
		t.Fatalf("types = %+v", s.Types)
	}
	l := s.Types[0]
	if l.Type.ID != typeID || l.Type.Name == "" {
		t.Fatalf("type = %+v", l.Type)
	}
	// dia A: regra 2, 0 no horário, 1 fora (déficit 2 = 1 não tocou + 1 fora do
	// horário); dia B: regra 1, 1 no horário, 1 bônus que paga UMA falha de A.
	if l.Expected != 3 || l.InSlot != 1 {
		t.Fatalf("expected=%d in_slot=%d; want 3/1", l.Expected, l.InSlot)
	}
	if l.Failures != 2 || l.FailuresAbsent != 1 || l.FailuresOffSlot != 1 {
		t.Fatalf("failures=%d absent=%d off=%d; want 2/1/1", l.Failures, l.FailuresAbsent, l.FailuresOffSlot)
	}
	if l.Compensated != 1 || l.Pending != 1 {
		t.Fatalf("compensadas=%d pendentes=%d; want 1/1", l.Compensated, l.Pending)
	}
	if l.LastCompensatedOn == nil || *l.LastCompensatedOn != diaB {
		t.Fatalf("last_compensated_on = %v; want %s", l.LastCompensatedOn, diaB)
	}
	if len(l.FailureDays) != 1 || l.FailureDays[0] != diaA {
		t.Fatalf("failure_days = %v; want [%s]", l.FailureDays, diaA)
	}
	// Os dias (contrato com o hub, spec 2026-12-15 §4.1): A com a falha e a parte
	// fora do horário; B com o bônus inteiro, mesmo tendo pago a falha de A.
	wantDias := []FailureDay{{Day: diaA, Failures: 2, FailuresOffSlot: 1}, {Day: diaB, Bonus: 1}}
	if !reflect.DeepEqual(l.Days, wantDias) {
		t.Fatalf("days = %+v; want %+v", l.Days, wantDias)
	}
}

// O dia de hoje nunca entra (só dias encerrados), mesmo com regra e sem tocada.
func TestCampaignFailures_ByMonth_HojeNaoEntra(t *testing.T) {
	ctx, pool := newTestDB(t)
	var todayBR string
	if err := pool.QueryRow(ctx,
		`SELECT (now() AT TIME ZONE 'America/Sao_Paulo')::date::text`).Scan(&todayBR); err != nil {
		t.Fatalf("today BR: %v", err)
	}
	client := insSeedClient(t, ctx, pool, "FM-Hoje")
	camp := insSeedCampaign(t, ctx, pool, client, todayBR, todayBR)
	typeID, _ := insSeedTypeAndMaterial(t, ctx, pool, client, "FM-Hoje")
	st := insSeedStation(t, ctx, pool, "FM-Hoje", 1000, 60, 40, 20, 50, 30, 30, 50, 20)
	insSeedDistributionRule(t, ctx, pool, camp, typeID, st, todayBR, todayBR, 0b1111111, "08:00", "20:00", 3)

	res, err := NewCampaignFailures(pool).ByMonth(ctx, camp)
	if err != nil {
		t.Fatalf("ByMonth: %v", err)
	}
	if len(res.Months) != 0 {
		t.Fatalf("months = %+v; want vazio", res.Months)
	}
	wantUntil := parseDate(todayBR).AddDate(0, 0, -1).Format("2006-01-02")
	if res.ComputedUntil != wantUntil {
		t.Fatalf("computed_until = %s; want %s", res.ComputedUntil, wantUntil)
	}
}

func TestCampaignFailures_ByMonth_NaoExiste(t *testing.T) {
	ctx, pool := newTestDB(t)
	_, err := NewCampaignFailures(pool).ByMonth(ctx, uuid.New())
	if err != ErrCampaignNotFound {
		t.Fatalf("err = %v; want ErrCampaignNotFound", err)
	}
}

// Cancelada responde, com o estado "cancelled" (spec §4), e os números CONGELAM
// no dia do cancelamento (inclusive): a view não congela sozinha, então o filtro
// é o mesmo do daily_summary. Regra de 1/dia de hoje-6 a hoje+4, sem tocadas,
// cancelada há 4 dias: só os dias até hoje-4 viram falha.
func TestCampaignFailures_ByMonth_CanceladaCongelaNoCancelamento(t *testing.T) {
	ctx, pool := newTestDB(t)
	var todayBR string
	if err := pool.QueryRow(ctx,
		`SELECT (now() AT TIME ZONE 'America/Sao_Paulo')::date::text`).Scan(&todayBR); err != nil {
		t.Fatalf("today BR: %v", err)
	}
	today := parseDate(todayBR)
	d := func(n int) string { return today.AddDate(0, 0, n).Format("2006-01-02") }
	client := insSeedClient(t, ctx, pool, "FM-Cancel")
	camp := insSeedCampaign(t, ctx, pool, client, d(-6), d(4))
	typeID, _ := insSeedTypeAndMaterial(t, ctx, pool, client, "FM-Cancel")
	st := insSeedStation(t, ctx, pool, "FM-Cancel", 1000, 60, 40, 20, 50, 30, 30, 50, 20)
	insSeedDistributionRule(t, ctx, pool, camp, typeID, st, d(-6), d(4), 0b1111111, "08:00", "20:00", 1)
	if _, err := pool.Exec(ctx,
		`UPDATE campaigns SET status = 'cancelada',
		        cancelled_at = ((now() AT TIME ZONE 'America/Sao_Paulo')::date - 4)::timestamp AT TIME ZONE 'America/Sao_Paulo' + interval '12 hours'
		 WHERE id = $1`, camp); err != nil {
		t.Fatalf("cancelar: %v", err)
	}
	res, err := NewCampaignFailures(pool).ByMonth(ctx, camp)
	if err != nil {
		t.Fatalf("ByMonth: %v", err)
	}
	if res.Campaign.State != "cancelled" {
		t.Fatalf("state = %q; want cancelled", res.Campaign.State)
	}
	if res.ComputedUntil != d(-4) {
		t.Fatalf("computed_until = %q; want %s", res.ComputedUntil, d(-4))
	}
	var days []string
	for _, m := range res.Months {
		for _, s := range m.Stations {
			for _, tr := range s.Types {
				days = append(days, tr.FailureDays...)
			}
		}
	}
	sort.Strings(days)
	want := []string{d(-6), d(-5), d(-4)}
	if strings.Join(days, ",") != strings.Join(want, ",") {
		t.Fatalf("failure_days = %v; want %v", days, want)
	}
}

// Campanha que terminou no passado: state "ended".
func TestCampaignFailures_ByMonth_Encerrada(t *testing.T) {
	ctx, pool := newTestDB(t)
	client := insSeedClient(t, ctx, pool, "FM-Ended")
	camp := insSeedCampaign(t, ctx, pool, client, "2026-11-01", "2026-11-10")
	res, err := NewCampaignFailures(pool).ByMonth(ctx, camp)
	if err != nil {
		t.Fatalf("ByMonth: %v", err)
	}
	if res.Campaign.State != "ended" {
		t.Fatalf("state = %q; want ended", res.Campaign.State)
	}
}

func ptrS(s string) *string { return &s }

func TestAgrupaPorMes_OrdemENulos(t *testing.T) {
	if got := agrupaPorMes(nil, nil, nil); got == nil || len(got) != 0 {
		t.Fatalf("vazio = %#v; want [] não-nil", got)
	}
	a, b, c := uuid.MustParse("00000000-0000-0000-0000-00000000000a"), uuid.MustParse("00000000-0000-0000-0000-00000000000b"), uuid.MustParse("00000000-0000-0000-0000-00000000000c")
	t1, t2 := uuid.MustParse("00000000-0000-0000-0000-0000000000f1"), uuid.MustParse("00000000-0000-0000-0000-0000000000f2")
	stations := map[uuid.UUID]MonthlyStationInfo{
		a: {ID: a, Name: "zeta"}, b: {ID: b, Name: "Beta"}, c: {ID: c, Name: "alfa"},
	}
	types := map[uuid.UUID]MonthlyTypeInfo{t1: {ID: t1, Name: "Spot"}, t2: {ID: t2, Name: "ao vivo"}}
	rows := []MonthTypeFailures{
		{Month: "2026-11", StationID: a, TypeID: t1, Failures: 3, Pending: 3, LastCompensatedOn: "2026-11-09"},
		{Month: "2026-11", StationID: b, TypeID: t1, Failures: 1, Pending: 0},
		{Month: "2026-11", StationID: c, TypeID: t1, Failures: 1, Pending: 0},
		{Month: "2026-11", StationID: c, TypeID: t2, Failures: 1, Pending: 0},
		{Month: "2026-12", StationID: a, TypeID: t1, BonusGift: 1},
	}
	got := agrupaPorMes(rows, stations, types)
	if len(got) != 2 || got[0].Month != "2026-11" || got[1].Month != "2026-12" {
		t.Fatalf("meses = %+v", got)
	}
	var names []string
	for _, s := range got[0].Stations {
		names = append(names, s.Station.Name)
	}
	if strings.Join(names, ",") != "zeta,alfa,Beta" {
		t.Fatalf("emissoras = %v; want zeta (3 pend), alfa, Beta", names)
	}
	alfa := got[0].Stations[1]
	if len(alfa.Types) != 2 || alfa.Types[0].Type.Name != "ao vivo" || alfa.Types[1].Type.Name != "Spot" {
		t.Fatalf("tipos = %+v", alfa.Types)
	}
	if alfa.Types[0].LastCompensatedOn != nil {
		t.Fatalf("last_compensated_on vazio devia ser nil")
	}
	if d := alfa.Types[0].Days; d == nil || len(d) != 0 {
		t.Fatalf("days de linha sem Days = %#v; want [] não-nil (o JSON nunca leva null)", d)
	}
	if l := got[0].Stations[0].Types[0].LastCompensatedOn; l == nil || *l != "2026-11-09" {
		t.Fatalf("last_compensated_on = %v", l)
	}
}

func TestMonthlyResult_JSONGolden(t *testing.T) {
	id := uuid.MustParse("00000000-0000-0000-0000-000000000001")
	cl := uuid.MustParse("00000000-0000-0000-0000-000000000002")
	res := MonthlyResult{
		Campaign:      MonthlyCampaign{ID: id, ClientID: cl, Name: "C", StartDate: "2026-11-01", EndDate: "2026-11-30", State: "active", HubCode: ptrS("EH-ABC123")},
		ComputedUntil: "2026-11-20",
		Months: []MonthlyMonth{{Month: "2026-11", Stations: []MonthlyStation{{
			Station: MonthlyStationInfo{ID: id, Name: "S", Dial: "99.9 FM", City: "Cidade", State: "SP"},
			Types: []MonthlyTypeRow{{Type: MonthlyTypeInfo{ID: id, Name: "T"}, Expected: 3, InSlot: 1,
				Failures: 2, FailuresAbsent: 1, FailuresOffSlot: 1, Compensated: 1, Pending: 1,
				LastCompensatedOn: ptrS("2026-11-05"), FailureDays: []string{"2026-11-03"}, BonusGift: 0,
				Days: []FailureDay{{Day: "2026-11-03", Failures: 2, FailuresOffSlot: 1}, {Day: "2026-11-05", Bonus: 1}}}},
		}}}},
	}
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"campaign":{"id":"00000000-0000-0000-0000-000000000001","name":"C","start_date":"2026-11-01","end_date":"2026-11-30","state":"active","hub_code":"EH-ABC123"},` +
		`"computed_until":"2026-11-20","months":[{"month":"2026-11","stations":[{"station":{"id":"00000000-0000-0000-0000-000000000001","name":"S","dial":"99.9 FM","city":"Cidade","state":"SP"},` +
		`"types":[{"type":{"id":"00000000-0000-0000-0000-000000000001","name":"T"},"expected":3,"in_slot":1,"failures":2,"failures_absent":1,"failures_off_slot":1,"compensated":1,"pending":1,` +
		`"last_compensated_on":"2026-11-05","failure_days":["2026-11-03"],"bonus_gift":0,` +
		`"days":[{"day":"2026-11-03","failures":2,"failures_off_slot":1,"bonus":0},{"day":"2026-11-05","failures":0,"failures_off_slot":0,"bonus":1}]}]}]}],"links":{"screen":null}}`
	if string(b) != want {
		t.Fatalf("json =\n%s\nwant\n%s", b, want)
	}
	if strings.Contains(string(b), "client_id") {
		t.Fatalf("client_id vazou")
	}
	empty, _ := json.Marshal(MonthlyResult{Months: agrupaPorMes(nil, nil, nil)})
	if !strings.Contains(string(empty), `"months":[]`) {
		t.Fatalf("months vazio = %s", empty)
	}
	e2, _ := json.Marshal(MonthlyMonth{Month: "x", Stations: []MonthlyStation{{Types: []MonthlyTypeRow{{FailureDays: []string{}, Days: []FailureDay{}}}}}})
	if !strings.Contains(string(e2), `"failure_days":[]`) || !strings.Contains(string(e2), `"days":[]`) {
		t.Fatalf("vazios = %s", e2)
	}
}

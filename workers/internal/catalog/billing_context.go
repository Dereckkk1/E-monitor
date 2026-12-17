package catalog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"radiocheck/internal/categorizer"
)

// ─── A resposta da rota POST /hub/campaigns/{campaignID}/billing-context ───
//
// Spec do hub 2026-12-16-cobranca-emissoras-design §5.3. O contrato é FIXO: o
// hub o valida estrito. Listas nunca nulas.

type BillingCampaign struct {
	ID         uuid.UUID `json:"id"`
	ClientID   uuid.UUID `json:"-"` // o escopo é conferido por ele; não sai
	Name       string    `json:"name"`
	ClientName string    `json:"client_name"`
	State      string    `json:"state"` // active | ended | cancelled (hubCampaignState)
}

type BillingStation struct {
	ID       uuid.UUID       `json:"id"`
	Name     string          `json:"name"`
	Dial     string          `json:"dial"` // makeDial: "100.9 FM", como a failures-by-month
	City     string          `json:"city"`
	State    string          `json:"state"`
	Contacts BillingContacts `json:"contacts"`
}

type BillingMaterial struct {
	ID    uuid.UUID `json:"id"`
	Title string    `json:"title"`
}

// BillingSlot: HH:MM como gravado — "24:00" sai "24:00".
type BillingSlot struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

type BillingDay struct {
	Day         string            `json:"day"`
	HasMaterial bool              `json:"has_material"`
	Materials   []BillingMaterial `json:"materials"`
	Slots       []BillingSlot     `json:"slots"`
}

type BillingItem struct {
	StationID uuid.UUID    `json:"station_id"`
	TypeID    uuid.UUID    `json:"type_id"`
	TypeName  string       `json:"type_name"`
	Days      []BillingDay `json:"days"`
}

type BillingContextResult struct {
	Campaign BillingCampaign  `json:"campaign"`
	Stations []BillingStation `json:"stations"`
	Items    []BillingItem    `json:"items"`
}

// BillingContextItemIn é um item do pedido do hub: emissora × tipo e os dias que
// ele vai cobrar (YYYY-MM-DD, válidos, sem repetição, em ordem — o handler garante).
type BillingContextItemIn struct {
	StationID uuid.UUID
	TypeID    uuid.UUID
	Days      []string
}

// ─── O dia (puro) ───

// billingRule é o recorte de uma distribution_rule que o dia usa.
type billingRule struct {
	typeID     uuid.UUID
	stationIDs []uuid.UUID
	rule       categorizer.Rule // StartDate, EndDate, WeekdayMask, MaterialIDs
	start, end string           // HH:MM como gravado
}

// billingOverride é o ajuste (distribution_override) da célula no dia.
type billingOverride struct {
	plays      int16
	start, end string
}

// billingLink é um vínculo campanha × material (campaign_materials + materials).
type billingLink struct {
	materialID       uuid.UUID
	title            string
	typeID           *uuid.UUID
	stations         []uuid.UUID
	addedAt          time.Time
	fingerprintReady bool
	fingerprintAt    *time.Time
}

// regrasDaCelula: as regras de (tipo, emissora), de qualquer dia — o carve-out
// precisa das de outros dias, como no loadRulesForCell.
func regrasDaCelula(todas []billingRule, typeID, stationID uuid.UUID) []billingRule {
	var out []billingRule
	for _, r := range todas {
		if r.typeID == typeID && slices.Contains(r.stationIDs, stationID) {
			out = append(out, r)
		}
	}
	return out
}

// billingDay monta um dia do contexto da cobrança para (emissora, tipo). PURA.
//
//   - Slots: a faixa do ajuste do dia, se houver (ele substitui as regras, como
//     no Settle); senão as faixas das regras da célula que cobrem o dia, sem
//     repetir, em ordem de início.
//   - Materials: os spots que podiam tocar e contar no dia — vinculados ao tipo,
//     valendo para a emissora (target_stations), vinculados ATÉ as 00:00 de
//     São Paulo do dia, inclusive (R4), com a fingerprint pronta até esse mesmo instante (divergência
//     1 do plano) e aceitos pela MESMA decisão do Settle
//     (categorizer.MaterialCountsOnDay).
//   - HasMaterial: algum spot em Materials. Sem nenhum, o dia não é cobrado (C9).
//   - Dia fora do período da campanha: sem faixas, sem spots.
//   - Emissora fora de campaigns.target_stations (campStations): sem spots, mas as
//     faixas saem como sempre. O worker não escuta a campanha nela, então a falta
//     não é da rádio. Sem histórico: vale a lista de hoje para todos os dias.
//   - Ajuste com plays_expected = 0: cota zero, não há o que cobrar — sem faixa e
//     sem spots.
func billingDay(dia string, cmp categorizer.Campaign, campStations []uuid.UUID, stationID, typeID uuid.UUID,
	cellRules []billingRule, ov *billingOverride, links []billingLink) BillingDay {
	out := BillingDay{Day: dia, Materials: []BillingMaterial{}, Slots: []BillingSlot{}}
	d, err := time.ParseInLocation("2006-01-02", dia, spLoc)
	if err != nil || dia < dateOnly(cmp.StartDate) || dia > dateOnly(cmp.EndDate) {
		return out
	}
	rules := make([]categorizer.Rule, len(cellRules))
	for i := range cellRules {
		rules[i] = cellRules[i].rule
	}
	var catOv *categorizer.Override
	if ov != nil && ov.plays <= 0 {
		return out
	}
	if ov != nil {
		catOv = &categorizer.Override{PlaysExpected: ov.plays}
		out.Slots = append(out.Slots, BillingSlot{Start: ov.start, End: ov.end})
	} else {
		visto := map[BillingSlot]bool{}
		for _, r := range cellRules {
			s := BillingSlot{Start: r.start, End: r.end}
			if categorizer.RuleCoversDay(r.rule, d) && !visto[s] {
				visto[s] = true
				out.Slots = append(out.Slots, s)
			}
		}
		slices.SortFunc(out.Slots, func(a, b BillingSlot) int {
			if c := strings.Compare(a.Start, b.Start); c != 0 {
				return c
			}
			return strings.Compare(a.End, b.End)
		})
	}
	if !slices.Contains(campStations, stationID) {
		return out // fora da campanha: o worker não a escuta ali
	}
	for _, l := range links {
		if l.typeID == nil || *l.typeID != typeID || !slices.Contains(l.stations, stationID) {
			continue
		}
		if l.addedAt.After(d) {
			continue // R4: vinculado depois de o dia começar (à meia-noite em ponto já valia)
		}
		if !l.fingerprintReady || (l.fingerprintAt != nil && l.fingerprintAt.After(d)) {
			continue // sem fingerprint antes do dia, o E-monitor não detecta
		}
		if !categorizer.MaterialCountsOnDay(d, cmp, l.materialID, rules, catOv) {
			continue
		}
		out.Materials = append(out.Materials, BillingMaterial{ID: l.materialID, Title: l.title})
	}
	slices.SortFunc(out.Materials, func(a, b BillingMaterial) int {
		if c := strings.Compare(a.Title, b.Title); c != 0 {
			return c
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})
	out.HasMaterial = len(out.Materials) > 0
	return out
}

// ─── O repositório ───

type BillingContextRepo struct {
	pool *pgxpool.Pool
}

func NewBillingContext(pool *pgxpool.Pool) *BillingContextRepo {
	return &BillingContextRepo{pool: pool}
}

type chaveAjuste struct {
	typeID, stationID uuid.UUID
	dia               string
}

// Build monta o contexto da cobrança de UMA campanha para os itens pedidos.
// Campanha inexistente ou de OUTRO cliente: ErrCampaignNotFound, antes de ler o
// resto (anti-oráculo, como o handler). Só leitura. Itens na ordem do pedido.
func (r *BillingContextRepo) Build(ctx context.Context, campaignID, clientID uuid.UUID, items []BillingContextItemIn) (*BillingContextResult, error) {
	var c BillingCampaign
	var start, end, today time.Time
	var status string
	var campStations []uuid.UUID
	err := r.pool.QueryRow(ctx, `
SELECT c.id, c.client_id, c.name, COALESCE(cl.name, ''), c.start_date, c.end_date, c.status, c.target_stations,
       (now() AT TIME ZONE 'America/Sao_Paulo')::date
FROM campaigns c
LEFT JOIN clients cl ON cl.id = c.client_id
WHERE c.id = $1`, campaignID).Scan(&c.ID, &c.ClientID, &c.Name, &c.ClientName, &start, &end, &status, &campStations, &today)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrCampaignNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("billing context: campaign: %w", err)
	}
	if c.ClientID != clientID {
		return nil, ErrCampaignNotFound
	}
	c.State = hubCampaignState(status, end, today)
	cmp := categorizer.Campaign{StartDate: start, EndDate: end}

	regras, err := r.regras(ctx, campaignID)
	if err != nil {
		return nil, err
	}
	primeiro, ultimo := intervaloDosDias(items)
	ajustes, err := r.ajustes(ctx, campaignID, primeiro, ultimo)
	if err != nil {
		return nil, err
	}
	vinculos, err := r.vinculos(ctx, campaignID)
	if err != nil {
		return nil, err
	}
	estacoes, err := r.emissoras(ctx, idsDistintos(items, func(i BillingContextItemIn) uuid.UUID { return i.StationID }))
	if err != nil {
		return nil, err
	}
	tipos, err := r.nomesDosTipos(ctx, idsDistintos(items, func(i BillingContextItemIn) uuid.UUID { return i.TypeID }))
	if err != nil {
		return nil, err
	}

	out := &BillingContextResult{Campaign: c, Stations: estacoes, Items: make([]BillingItem, 0, len(items))}
	for _, it := range items {
		cel := regrasDaCelula(regras, it.TypeID, it.StationID)
		item := BillingItem{StationID: it.StationID, TypeID: it.TypeID, TypeName: tipos[it.TypeID], Days: make([]BillingDay, 0, len(it.Days))}
		for _, dia := range it.Days {
			var ov *billingOverride
			if o, ok := ajustes[chaveAjuste{it.TypeID, it.StationID, dia}]; ok {
				ov = &o
			}
			item.Days = append(item.Days, billingDay(dia, cmp, campStations, it.StationID, it.TypeID, cel, ov, vinculos))
		}
		out.Items = append(out.Items, item)
	}
	return out, nil
}

func intervaloDosDias(items []BillingContextItemIn) (string, string) {
	primeiro, ultimo := "9999-12-31", "0001-01-01"
	for _, it := range items {
		for _, d := range it.Days {
			primeiro, ultimo = min(primeiro, d), max(ultimo, d)
		}
	}
	return primeiro, ultimo
}

func idsDistintos(items []BillingContextItemIn, de func(BillingContextItemIn) uuid.UUID) []uuid.UUID {
	visto := map[uuid.UUID]bool{}
	var out []uuid.UUID
	for _, it := range items {
		if id := de(it); !visto[id] {
			visto[id] = true
			out = append(out, id)
		}
	}
	return out
}

// regras: TODAS as regras da campanha. `left(time::text, 5)` por consistência com o
// resto da rota ("24:00" sai "24:00"; to_char(…, 'HH24:MI') também o preserva). Esta
// rota não passa pelo time.Parse do categorizador, que lê 24:00 como 00:00.
func (r *BillingContextRepo) regras(ctx context.Context, campaignID uuid.UUID) ([]billingRule, error) {
	rows, err := r.pool.Query(ctx, `
SELECT type_id, station_ids, material_ids, start_date, end_date, weekday_mask,
       left(time_start::text, 5), left(time_end::text, 5)
FROM distribution_rules
WHERE campaign_id = $1`, campaignID)
	if err != nil {
		return nil, fmt.Errorf("billing context: rules: %w", err)
	}
	defer rows.Close()
	var out []billingRule
	for rows.Next() {
		var b billingRule
		if err := rows.Scan(&b.typeID, &b.stationIDs, &b.rule.MaterialIDs, &b.rule.StartDate, &b.rule.EndDate,
			&b.rule.WeekdayMask, &b.start, &b.end); err != nil {
			return nil, fmt.Errorf("billing context: scan rule: %w", err)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (r *BillingContextRepo) ajustes(ctx context.Context, campaignID uuid.UUID, de, ate string) (map[chaveAjuste]billingOverride, error) {
	rows, err := r.pool.Query(ctx, `
SELECT type_id, station_id, to_char(for_date, 'YYYY-MM-DD'), plays_expected,
       left(time_start::text, 5), left(time_end::text, 5)
FROM distribution_overrides
WHERE campaign_id = $1 AND for_date BETWEEN $2::date AND $3::date`, campaignID, de, ate)
	if err != nil {
		return nil, fmt.Errorf("billing context: overrides: %w", err)
	}
	defer rows.Close()
	out := map[chaveAjuste]billingOverride{}
	for rows.Next() {
		var k chaveAjuste
		var o billingOverride
		if err := rows.Scan(&k.typeID, &k.stationID, &k.dia, &o.plays, &o.start, &o.end); err != nil {
			return nil, fmt.Errorf("billing context: scan override: %w", err)
		}
		out[k] = o
	}
	return out, rows.Err()
}

func (r *BillingContextRepo) vinculos(ctx context.Context, campaignID uuid.UUID) ([]billingLink, error) {
	rows, err := r.pool.Query(ctx, `
SELECT cm.material_id, m.title, m.type_id, cm.target_stations, cm.added_at,
       m.fingerprint_status = 'ready', m.fingerprint_generated_at
FROM campaign_materials cm
JOIN materials m ON m.id = cm.material_id
WHERE cm.campaign_id = $1`, campaignID)
	if err != nil {
		return nil, fmt.Errorf("billing context: links: %w", err)
	}
	defer rows.Close()
	var out []billingLink
	for rows.Next() {
		var l billingLink
		if err := rows.Scan(&l.materialID, &l.title, &l.typeID, &l.stations, &l.addedAt, &l.fingerprintReady, &l.fingerprintAt); err != nil {
			return nil, fmt.Errorf("billing context: scan link: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// emissoras: o cadastro e os contatos. Emissora fora do catálogo não volta.
func (r *BillingContextRepo) emissoras(ctx context.Context, ids []uuid.UUID) ([]BillingStation, error) {
	out := []BillingStation{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `
SELECT s.id, s.name, COALESCE(s.band, ''), COALESCE(to_char(s.frequency_mhz, 'FM999990.0'), ''),
       COALESCE(s.city, ''), COALESCE(TRIM(s.state), ''),
       COALESCE(b.emails_to, '{}'), COALESCE(b.emails_cc, '{}'), COALESCE(b.phones, '{}')
FROM stations s
LEFT JOIN station_billing_contacts b ON b.station_id = s.id
WHERE s.id = ANY($1)
ORDER BY s.name, s.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("billing context: stations: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var s BillingStation
		var band, freq string
		if err := rows.Scan(&s.ID, &s.Name, &band, &freq, &s.City, &s.State,
			&s.Contacts.To, &s.Contacts.Cc, &s.Contacts.Phones); err != nil {
			return nil, fmt.Errorf("billing context: scan station: %w", err)
		}
		s.Dial = makeDial(freq, band)
		s.Contacts.To, s.Contacts.Cc, s.Contacts.Phones = naoNulo(s.Contacts.To), naoNulo(s.Contacts.Cc), naoNulo(s.Contacts.Phones)
		out = append(out, s)
	}
	return out, rows.Err()
}

func (r *BillingContextRepo) nomesDosTipos(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := r.pool.Query(ctx, `SELECT id, name FROM material_types WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("billing context: types: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var nome string
		if err := rows.Scan(&id, &nome); err != nil {
			return nil, fmt.Errorf("billing context: scan type: %w", err)
		}
		out[id] = nome
	}
	return out, rows.Err()
}

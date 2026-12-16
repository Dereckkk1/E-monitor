package catalog

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
)

// Fotografia da situação das falhas que o hub manda ao E-monitor — Sugestão #44,
// spec do hub docs/superpowers/specs/2026-12-16-cs-situacao-falhas-emonitor-design.md
// §4.2 e o contrato do evento `failure_status.replace` (combinado com o plano do
// hub de 2026-12-16). Função pura: só lê e confere. Quem grava é
// HubFailureStatusRepo.Replace (hub_failure_status.go).

// As situações (F1/F2). `parcial` = pago em parte; o `remainder` diz o que vale
// para o resto.
const (
	SituacaoEmVerificacao = "em_verificacao"
	SituacaoBonificada    = "bonificada"
	SituacaoParcial       = "parcial"
	SituacaoFalhou        = "falhou"
	SituacaoAlinhado      = "alinhado"
)

// MaxFalhasPorDia é o teto de `failures` (e, por paid ≤ failures, de `paid`) num
// dia de uma emissora × tipo. É o maior `plays_expected` que um override de célula
// guarda (SMALLINT, migration 0017) — a maior cota que o E-monitor sabe exprimir
// numa célula-dia; a falha do dia não passa da cota, então contagem sincera nunca
// chega aqui. Um teto menor (10000, por exemplo) recusaria com 400 a fotografia
// INTEIRA da campanha por causa de um override grande digitado aqui mesmo. Bem
// abaixo de 2^31: sem teto, 2^32+1 virava 1 calado no int4 e 2^31 dava 500 (e DLQ
// no hub).
const MaxFalhasPorDia = math.MaxInt16

// ToleranciaRelogioHub é quanto o snapshot_at pode estar à frente do relógio daqui
// (a diferença normal entre os relógios do hub e do E-monitor). Mais que isso é
// fora do contrato: aceito, levaria a marca d'água da campanha ao futuro e toda
// fotografia sincera seguinte seria "mais velha" — a campanha congelaria até o
// relógio daqui alcançá-lo.
const ToleranciaRelogioHub = 10 * time.Minute

// ErrInvalidHubFailureSnapshot: o corpo fere o contrato. O receptor responde 400.
var ErrInvalidHubFailureSnapshot = errors.New("fotografia de falhas fora do contrato")

// HubFailureSnapshot é a fotografia de UMA campanha do E-monitor. Days vazio (não
// nil) = apagar a fotografia da campanha.
type HubFailureSnapshot struct {
	CampaignID    uuid.UUID
	SnapshotAt    time.Time  // quando o hub gerou (UTC)
	ComputedUntil *time.Time // até que dia a conta do hub vai; nil = o hub não disse
	Days          []HubFailureDay
}

// HubFailureDay é um dia com falha de uma emissora × tipo.
type HubFailureDay struct {
	StationID uuid.UUID
	TypeID    uuid.UUID
	Day       time.Time   // data de calendário, meia-noite UTC
	Situation string      // uma das Situacao*
	Failures  int         // > 0
	Paid      int         // 0..Failures
	PaidOn    []time.Time // exatamente Paid datas, cada uma > Day, em ordem (pode repetir)
	Remainder *string     // só com Situation = parcial: falhou | alinhado | em_verificacao
}

// Formato de fio: ponteiros e slices para distinguir "ausente/nulo" de "zero".
type hubFailureSnapshotWire struct {
	CampaignID    *string             `json:"campaign_id"`
	SnapshotAt    *string             `json:"snapshot_at"`
	ComputedUntil *string             `json:"computed_until"`
	Days          []hubFailureDayWire `json:"days"`
}

type hubFailureDayWire struct {
	StationID *string  `json:"station_id"`
	TypeID    *string  `json:"type_id"`
	Day       *string  `json:"day"`
	Situation *string  `json:"situation"`
	Failures  *int     `json:"failures"`
	Paid      *int     `json:"paid"`
	PaidOn    []string `json:"paid_on"`
	Remainder *string  `json:"remainder"`
}

func foraDoContrato(formato string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidHubFailureSnapshot, fmt.Sprintf(formato, args...))
}

// diaDoContrato lê AAAA-MM-DD estrito (ida e volta: "2026-11-4" não passa).
func diaDoContrato(s string) (time.Time, bool) {
	d, err := time.Parse(time.DateOnly, s)
	if err != nil || d.Format(time.DateOnly) != s {
		return time.Time{}, false
	}
	return d, true
}

// ParseHubFailureSnapshot lê o `data` do `failure_status.replace` e confere o
// contrato inteiro. Todo erro devolvido satisfaz
// errors.Is(err, ErrInvalidHubFailureSnapshot). Campos desconhecidos são tolerados
// (o hub pode mandar eventId/emitidoEm junto, como no post_sale.upsert); campos do
// contrato ausentes ou nulos, não — exceto `computed_until` e `remainder`, que
// podem ser null. `agora` é o relógio daqui (o receptor passa time.Now): um
// snapshot_at mais de ToleranciaRelogioHub à frente dele é recusado.
func ParseHubFailureSnapshot(raw []byte, agora time.Time) (*HubFailureSnapshot, error) {
	var w hubFailureSnapshotWire
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, foraDoContrato("json: %v", err)
	}
	if w.CampaignID == nil {
		return nil, foraDoContrato("campaign_id ausente")
	}
	campanha, err := uuid.Parse(*w.CampaignID)
	if err != nil {
		return nil, foraDoContrato("campaign_id %q não é uuid", *w.CampaignID)
	}
	if w.SnapshotAt == nil {
		return nil, foraDoContrato("snapshot_at ausente")
	}
	em, err := time.Parse(time.RFC3339, *w.SnapshotAt)
	if err != nil {
		return nil, foraDoContrato("snapshot_at %q não é ISO-8601 com fuso", *w.SnapshotAt)
	}
	if limite := agora.Add(ToleranciaRelogioHub); em.After(limite) {
		return nil, foraDoContrato("snapshot_at %s está mais de %s à frente do relógio daqui (%s)",
			em.UTC().Format(time.RFC3339Nano), ToleranciaRelogioHub, agora.UTC().Format(time.RFC3339Nano))
	}
	s := &HubFailureSnapshot{CampaignID: campanha, SnapshotAt: em.UTC()}
	if w.ComputedUntil != nil {
		ate, ok := diaDoContrato(*w.ComputedUntil)
		if !ok {
			return nil, foraDoContrato("computed_until %q não é AAAA-MM-DD", *w.ComputedUntil)
		}
		s.ComputedUntil = &ate
	}
	if w.Days == nil {
		return nil, foraDoContrato("days ausente (fotografia vazia é [])")
	}
	s.Days = make([]HubFailureDay, 0, len(w.Days))
	vistos := make(map[string]struct{}, len(w.Days))
	for i, dw := range w.Days {
		d, err := lerDiaDeFalha(dw)
		if err != nil {
			return nil, fmt.Errorf("days[%d]: %w", i, err)
		}
		chave := d.StationID.String() + "|" + d.TypeID.String() + "|" + d.Day.Format(time.DateOnly)
		if _, repetido := vistos[chave]; repetido {
			return nil, foraDoContrato("days[%d]: emissora × tipo × dia repetido (%s)", i, chave)
		}
		vistos[chave] = struct{}{}
		s.Days = append(s.Days, d)
	}
	return s, nil
}

func lerDiaDeFalha(w hubFailureDayWire) (HubFailureDay, error) {
	var d HubFailureDay
	if w.StationID == nil || w.TypeID == nil || w.Day == nil || w.Situation == nil ||
		w.Failures == nil || w.Paid == nil || w.PaidOn == nil {
		return d, foraDoContrato("campo obrigatório ausente (station_id, type_id, day, situation, failures, paid, paid_on)")
	}
	var err error
	if d.StationID, err = uuid.Parse(*w.StationID); err != nil {
		return d, foraDoContrato("station_id %q não é uuid", *w.StationID)
	}
	if d.TypeID, err = uuid.Parse(*w.TypeID); err != nil {
		return d, foraDoContrato("type_id %q não é uuid", *w.TypeID)
	}
	var ok bool
	if d.Day, ok = diaDoContrato(*w.Day); !ok {
		return d, foraDoContrato("day %q não é AAAA-MM-DD", *w.Day)
	}
	d.Situation = *w.Situation
	switch d.Situation {
	case SituacaoEmVerificacao, SituacaoBonificada, SituacaoParcial, SituacaoFalhou, SituacaoAlinhado:
	default:
		return d, foraDoContrato("situation %q desconhecida", d.Situation)
	}
	d.Failures, d.Paid = *w.Failures, *w.Paid
	if d.Failures <= 0 || d.Failures > MaxFalhasPorDia {
		return d, foraDoContrato("failures %d: tem de estar em 1..%d", d.Failures, MaxFalhasPorDia)
	}
	// Com failures no teto, paid ≤ failures põe paid no teto também.
	if d.Paid < 0 || d.Paid > d.Failures {
		return d, foraDoContrato("paid %d fora de 0..failures (%d)", d.Paid, d.Failures)
	}
	if len(w.PaidOn) != d.Paid {
		return d, foraDoContrato("paid_on tem %d datas e paid é %d", len(w.PaidOn), d.Paid)
	}
	d.PaidOn = make([]time.Time, 0, len(w.PaidOn))
	for _, ps := range w.PaidOn {
		p, ok := diaDoContrato(ps)
		if !ok {
			return d, foraDoContrato("paid_on %q não é AAAA-MM-DD", ps)
		}
		if !p.After(d.Day) {
			return d, foraDoContrato("paid_on %s não é posterior a day %s", ps, *w.Day)
		}
		if n := len(d.PaidOn); n > 0 && p.Before(d.PaidOn[n-1]) {
			return d, foraDoContrato("paid_on fora de ordem")
		}
		d.PaidOn = append(d.PaidOn, p)
	}
	// Coerência da F2: a situação e o que foi pago contam a mesma história.
	switch d.Situation {
	case SituacaoBonificada:
		if d.Paid != d.Failures {
			return d, foraDoContrato("bonificada exige paid = failures")
		}
	case SituacaoParcial:
		if d.Paid == 0 || d.Paid == d.Failures {
			return d, foraDoContrato("parcial exige 0 < paid < failures")
		}
		if w.Remainder == nil {
			return d, foraDoContrato("parcial exige remainder")
		}
		switch *w.Remainder {
		case SituacaoFalhou, SituacaoAlinhado, SituacaoEmVerificacao:
		default:
			return d, foraDoContrato("remainder %q desconhecido", *w.Remainder)
		}
		resto := *w.Remainder
		d.Remainder = &resto
	default: // em_verificacao, falhou, alinhado: nada pago
		if d.Paid != 0 {
			return d, foraDoContrato("%s exige paid = 0", d.Situation)
		}
	}
	if d.Situation != SituacaoParcial && w.Remainder != nil {
		return d, foraDoContrato("remainder só com situation = parcial")
	}
	return d, nil
}

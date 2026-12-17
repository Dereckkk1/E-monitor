package catalog

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BillingContacts são os contatos de cobrança de uma emissora (Sugestão #43,
// spec do hub 2026-12-16-cobranca-emissoras-design §5.1): o hub manda toda
// segunda a cobrança das falhas para To, com Cc em cópia. Phones ficam
// guardados para a cobrança por WhatsApp (2027). Listas nunca nulas.
type BillingContacts struct {
	To     []string `json:"to"`
	Cc     []string `json:"cc"`
	Phones []string `json:"phones"`
}

const (
	MaxBillingEmails = 20 // por lista (Para, Cc)
	MaxBillingPhones = 10
	maxEmailLen      = 254
	maxPhoneLen      = 40
)

// ErrInvalidBillingContacts: e-mail ou telefone recusado. A mensagem diz qual,
// e é a que a tela mostra (o handler responde 400 com ela).
var ErrInvalidBillingContacts = errors.New("contatos de cobrança inválidos")

var (
	// Endereço puro, sem nome ("Fulano <a@b>") nem espaço: o que vai no envelope.
	emailDeCobranca = regexp.MustCompile(`^[a-z0-9!#$%&'*+/=?^_{|}~-]+(?:\.[a-z0-9!#$%&'*+/=?^_{|}~-]+)*@[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*\.[a-z]{2,}$`)
	// Só dígitos e a pontuação de telefone; o hífen é o ASCII (a planilha traz
	// U+2011, que tem de ser trocado antes).
	telefoneDeCobranca = regexp.MustCompile(`^[0-9 ()+.\-]+$`)
)

// NormalizeBillingContacts limpa (espaços, minúsculas), tira repetidos (o Cc
// perde quem já está no Para) e recusa o que não serve, com a mensagem dizendo
// o quê. Ordem preservada. Listas vazias são válidas: Para vazio = a emissora
// não recebe a cobrança.
func NormalizeBillingContacts(in BillingContacts) (BillingContacts, error) {
	to, err := normalizaEmails(in.To, "Para")
	if err != nil {
		return BillingContacts{}, err
	}
	cc, err := normalizaEmails(in.Cc, "Cc")
	if err != nil {
		return BillingContacts{}, err
	}
	noPara := make(map[string]bool, len(to))
	for _, e := range to {
		noPara[e] = true
	}
	ccSemPara := make([]string, 0, len(cc))
	for _, e := range cc {
		if !noPara[e] {
			ccSemPara = append(ccSemPara, e)
		}
	}
	phones, err := normalizaTelefones(in.Phones)
	if err != nil {
		return BillingContacts{}, err
	}
	if len(to) > MaxBillingEmails {
		return BillingContacts{}, fmt.Errorf("%w: no máximo %d e-mails em Para", ErrInvalidBillingContacts, MaxBillingEmails)
	}
	if len(ccSemPara) > MaxBillingEmails {
		return BillingContacts{}, fmt.Errorf("%w: no máximo %d e-mails em Cc", ErrInvalidBillingContacts, MaxBillingEmails)
	}
	if len(phones) > MaxBillingPhones {
		return BillingContacts{}, fmt.Errorf("%w: no máximo %d telefones", ErrInvalidBillingContacts, MaxBillingPhones)
	}
	return BillingContacts{To: to, Cc: ccSemPara, Phones: phones}, nil
}

func normalizaEmails(lista []string, campo string) ([]string, error) {
	out := []string{}
	visto := map[string]bool{}
	for _, bruto := range lista {
		e := strings.ToLower(strings.TrimSpace(bruto))
		if e == "" {
			continue
		}
		if len(e) > maxEmailLen || !emailDeCobranca.MatchString(e) {
			return nil, fmt.Errorf("%w: e-mail inválido em %s: %q", ErrInvalidBillingContacts, campo, strings.TrimSpace(bruto))
		}
		if visto[e] {
			continue
		}
		visto[e] = true
		out = append(out, e)
	}
	return out, nil
}

func normalizaTelefones(lista []string) ([]string, error) {
	out := []string{}
	visto := map[string]bool{}
	for _, bruto := range lista {
		p := strings.Join(strings.Fields(bruto), " ")
		if p == "" {
			continue
		}
		digitos := 0
		var chave strings.Builder
		for _, r := range p {
			if r >= '0' && r <= '9' {
				digitos++
				chave.WriteRune(r)
			}
		}
		if len(p) > maxPhoneLen || !telefoneDeCobranca.MatchString(p) || digitos < 8 || digitos > 15 {
			return nil, fmt.Errorf("%w: telefone inválido: %q", ErrInvalidBillingContacts, strings.TrimSpace(bruto))
		}
		// Repetido por dígitos: "1155550101" e "(11) 5555-0101" são o mesmo número.
		if visto[chave.String()] {
			continue
		}
		visto[chave.String()] = true
		out = append(out, p)
	}
	return out, nil
}

// naoNulo: o JSON da resposta nunca leva null no lugar de lista.
func naoNulo(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// StationBillingContacts é o que a tela lê e grava: os contatos e de onde
// vieram. Source/UpdatedAt/UpdatedBy nil = a emissora nunca teve contato.
type StationBillingContacts struct {
	StationID uuid.UUID `json:"station_id"`
	BillingContacts
	Source    *string    `json:"source"` // planilha | tela
	UpdatedAt *time.Time `json:"updated_at"`
	UpdatedBy *uuid.UUID `json:"updated_by"`
}

type BillingContactsRepo struct {
	pool *pgxpool.Pool
}

func NewBillingContacts(pool *pgxpool.Pool) *BillingContactsRepo {
	return &BillingContactsRepo{pool: pool}
}

// Get devolve os contatos da emissora. Emissora sem linha: listas vazias e o
// resto nil. Emissora inexistente: pgx.ErrNoRows.
func (r *BillingContactsRepo) Get(ctx context.Context, stationID uuid.UUID) (*StationBillingContacts, error) {
	out := StationBillingContacts{StationID: stationID}
	err := r.pool.QueryRow(ctx, `
		SELECT COALESCE(b.emails_to, '{}'), COALESCE(b.emails_cc, '{}'), COALESCE(b.phones, '{}'),
		       b.source, b.updated_at, b.updated_by
		FROM stations s
		LEFT JOIN station_billing_contacts b ON b.station_id = s.id
		WHERE s.id = $1`, stationID).Scan(&out.To, &out.Cc, &out.Phones, &out.Source, &out.UpdatedAt, &out.UpdatedBy)
	if err != nil {
		return nil, err
	}
	out.To, out.Cc, out.Phones = naoNulo(out.To), naoNulo(out.Cc), naoNulo(out.Phones)
	return &out, nil
}

// Put grava os contatos como `tela` (substitui os três; não junta). Normaliza
// de novo (cinto e suspensório: o handler já normalizou). Emissora inexistente:
// pgx.ErrNoRows.
func (r *BillingContactsRepo) Put(ctx context.Context, stationID uuid.UUID, c BillingContacts, by *uuid.UUID) (*StationBillingContacts, error) {
	n, err := NormalizeBillingContacts(c)
	if err != nil {
		return nil, err
	}
	out := StationBillingContacts{StationID: stationID}
	err = r.pool.QueryRow(ctx, `
		INSERT INTO station_billing_contacts (station_id, emails_to, emails_cc, phones, source, updated_at, updated_by)
		VALUES ($1, $2, $3, $4, 'tela', NOW(), $5)
		ON CONFLICT (station_id) DO UPDATE SET
		  emails_to  = EXCLUDED.emails_to,
		  emails_cc  = EXCLUDED.emails_cc,
		  phones     = EXCLUDED.phones,
		  source     = 'tela',
		  updated_at = NOW(),
		  updated_by = EXCLUDED.updated_by
		RETURNING emails_to, emails_cc, phones, source, updated_at, updated_by`,
		stationID, n.To, n.Cc, n.Phones, by).Scan(&out.To, &out.Cc, &out.Phones, &out.Source, &out.UpdatedAt, &out.UpdatedBy)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" && pgErr.ConstraintName == "station_billing_contacts_station_id_fkey" {
			return nil, pgx.ErrNoRows
		}
		return nil, fmt.Errorf("billing contacts put: %w", err)
	}
	out.To, out.Cc, out.Phones = naoNulo(out.To), naoNulo(out.Cc), naoNulo(out.Phones)
	return &out, nil
}

// InsertBillingContactsIfAbsent é a escrita da carga inicial
// (cmd/importar-contatos-cobranca): grava como `planilha` SÓ se a emissora ainda
// não tem linha — nunca sobrescreve contato da tela nem de carga anterior.
// Devolve se gravou. Na transação do comando (tudo ou nada).
func InsertBillingContactsIfAbsent(ctx context.Context, tx pgx.Tx, stationID uuid.UUID, c BillingContacts) (bool, error) {
	n, err := NormalizeBillingContacts(c)
	if err != nil {
		return false, err
	}
	// Sem nada para guardar não grava linha: uma linha vazia de `planilha` faria
	// qualquer carga corrigida pular a emissora.
	if len(n.To) == 0 && len(n.Cc) == 0 && len(n.Phones) == 0 {
		return false, nil
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO station_billing_contacts (station_id, emails_to, emails_cc, phones, source, updated_at)
		VALUES ($1, $2, $3, $4, 'planilha', NOW())
		ON CONFLICT (station_id) DO NOTHING`, stationID, n.To, n.Cc, n.Phones)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

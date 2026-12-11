package postsale

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"
)

// Espelho de pós-venda entre hub e E-monitor — spec do hub
// 2026-12-10-espelho-pos-venda-hub-emonitor.md.
//
// O pós-venda ENVIADO numa plataforma aparece na lista da equipe da outra, só
// para consulta (D1). Este arquivo tem as três peças do lado do E-monitor:
//
//   - a Ficha (§3): o formato que viaja nos dois sentidos, idêntico;
//   - a EMISSÃO (§4.1): `pos_venda.upsert` ao hub, nunca bloqueando a resposta;
//   - o ESPELHO (§6): gravar a ficha que o hub mandou, na tabela
//     post_sale_mirrors, e listá-la junto com os próprios.
//
// ⚠️ D4 — nada de e-mail, nunca. A ficha espelhada vive numa tabela SEM
// destinatário, token e status; nenhuma função daqui chama o mailer, e a
// emissão só nasce de pós-venda PRÓPRIO (post_sale_reports). É a tabela
// separada que faz o espelho não poder entrar em envio, reenvio, revogação nem
// pendência: não há linha lá para essas consultas encontrarem.

// FormatoISO é o ISO 8601 com milissegundos em UTC ("2026-12-10T15:04:05.000Z"),
// o `toISOString()` do JS. Milissegundo, e não segundo: o `atualizadoEm` é a
// regra do "guarda só se for mais novo", e dois eventos no mesmo segundo
// precisam ter ordem. É o mesmo formato de acoes.FormatoISO; fica duplicado
// aqui porque o postsale não importa o acoes.
const FormatoISO = "2006-01-02T15:04:05.000Z"

// Ficha é o pós-venda no formato do §3 — o mesmo nos dois sentidos.
type Ficha struct {
	ID        string          `json:"id"`
	ClienteID string          `json:"clienteId"`
	Titulo    string          `json:"titulo"`
	Meios     []string        `json:"meios"`
	Campanhas []FichaCampanha `json:"campanhas"`
	// Periodo é nulo quando nenhum bloco/campanha tem data.
	Periodo      *FichaPeriodo  `json:"periodo"`
	CriadoEm     string         `json:"criadoEm"`
	EnviadoEm    string         `json:"enviadoEm"`
	Aberturas    FichaAberturas `json:"aberturas"`
	Link         string         `json:"link"`
	AtualizadoEm string         `json:"atualizadoEm"`
}

// FichaCampanha é uma campanha da ficha. Codigo é o código EH- (campaigns.hub_code),
// nulo quando a campanha não tem.
type FichaCampanha struct {
	ID     string  `json:"id"`
	Nome   string  `json:"nome"`
	Codigo *string `json:"codigo"`
}

// FichaPeriodo são datas de calendário (YYYY-MM-DD), sem fuso.
type FichaPeriodo struct {
	De  string `json:"de"`
	Ate string `json:"ate"`
}

// FichaAberturas é a MESMA conta que a lista da origem mostra ("abriram X de Y").
type FichaAberturas struct {
	Abriram int `json:"abriram"`
	Total   int `json:"total"`
}

// MeioRadio e MeioOOH são os valores de Ficha.Meios.
const (
	MeioRadio = "radio"
	MeioOOH   = "ooh"
)

var diaRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// ErrFichaInvalida é a ficha malformada: o receptor responde 400.
// ErrCursorInvalido: o cursor da paginação não é um id.
var ErrCursorInvalido = errors.New("postsale: cursor inválido")

var ErrFichaInvalida = errors.New("postsale: ficha inválida")

func (f Ficha) invalida(motivo string) error {
	return fmt.Errorf("%w: %s", ErrFichaInvalida, motivo)
}

// Validar confere o que o espelho precisa para gravar sem adivinhar. Devolve
// ErrFichaInvalida (embrulhado) com o motivo — que nunca carrega dado pessoal.
func (f Ficha) Validar() error {
	if strings.TrimSpace(f.ID) == "" {
		return f.invalida("id ausente")
	}
	if strings.TrimSpace(f.ClienteID) == "" {
		return f.invalida("clienteId ausente")
	}
	if strings.TrimSpace(f.Titulo) == "" {
		return f.invalida("titulo ausente")
	}
	if len(f.Meios) == 0 {
		return f.invalida("meios vazio")
	}
	for _, m := range f.Meios {
		if m != MeioRadio && m != MeioOOH {
			return f.invalida("meio desconhecido")
		}
	}
	for _, c := range f.Campanhas {
		if strings.TrimSpace(c.ID) == "" {
			return f.invalida("campanha sem id")
		}
	}
	if f.Periodo != nil {
		de, ate := f.Periodo.De, f.Periodo.Ate
		if !diaRe.MatchString(de) || !diaRe.MatchString(ate) {
			return f.invalida("periodo fora de YYYY-MM-DD")
		}
		d1, e1 := time.Parse("2006-01-02", de)
		d2, e2 := time.Parse("2006-01-02", ate)
		if e1 != nil || e2 != nil || d1.After(d2) {
			return f.invalida("periodo invertido ou inexistente")
		}
	}
	if _, err := time.Parse(time.RFC3339, f.CriadoEm); err != nil {
		return f.invalida("criadoEm não é ISO 8601")
	}
	if _, err := time.Parse(time.RFC3339, f.EnviadoEm); err != nil {
		return f.invalida("enviadoEm não é ISO 8601")
	}
	if _, err := time.Parse(time.RFC3339, f.AtualizadoEm); err != nil {
		return f.invalida("atualizadoEm não é ISO 8601")
	}
	if f.Aberturas.Abriram < 0 || f.Aberturas.Total < 0 {
		return f.invalida("aberturas negativas")
	}
	// O link vira <a href> numa aba nova: só http(s), nunca javascript: ou data:.
	u, err := url.Parse(f.Link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return f.invalida("link não é http(s)")
	}
	return nil
}

// ── Emissão (§4.1) ──────────────────────────────────────────────────────────

// Emissor é o que a emissão precisa do hub.Client — interface para o teste
// capturar o que sai sem subir HTTP, e para o postsale não importar o hub.
type Emissor interface {
	Emitir(ctx context.Context, tipo string, dados any) error
}

// TipoEventoHub é o `tipo` do envelope da porta de plataforma do hub.
const TipoEventoHub = "pos_venda.upsert"

type avisoHub struct {
	emissor Emissor
	baseURL string
	wg      sync.WaitGroup
}

// SetHub liga a emissão ao hub. Sem isto (hub não configurado, ou teste) o
// repositório não emite nada. baseURL é a base pública do frontend, de onde
// sai o `link` da ficha. Chamar uma vez, no boot, antes de servir pedidos.
func (r *Repo) SetHub(e Emissor, baseURL string) {
	r.aviso = &avisoHub{emissor: e, baseURL: strings.TrimRight(baseURL, "/")}
}

// AguardarAvisos espera as emissões em voo terminarem. Serve ao teste e ao
// desligamento limpo; o caminho de resposta HTTP nunca o chama.
func (r *Repo) AguardarAvisos() {
	if r.aviso != nil {
		r.aviso.wg.Wait()
	}
}

// avisarHub emite a ficha do pós-venda PRÓPRIO `id` ao hub, em segundo plano.
//
// Nunca bloqueia nem falha o chamador: abrir o link do cliente não espera o hub
// (a página é o produto), e o envio de e-mail nem se entera. Contexto próprio e
// com prazo — o do pedido é cancelado quando a resposta sai, e o aviso morreria
// no meio. Erro vai ao log (só ids, sem e-mail); o evento que se perder volta
// pela conferência diária do hub (`GET /hub/pos-vendas`, §4.3).
func (r *Repo) avisarHub(id uuid.UUID) {
	a := r.aviso
	if a == nil || a.emissor == nil {
		return
	}
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		ficha, err := r.fichaDe(ctx, id, a.baseURL)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return // rascunho ou sumiu: rascunho nunca atravessa (D2)
			}
			zap.L().Error("hub: "+TipoEventoHub+" não montou a ficha",
				zap.String("pos_venda_id", id.String()), zap.Error(err))
			return
		}
		if err := a.emissor.Emitir(ctx, TipoEventoHub, map[string]any{"posVenda": ficha}); err != nil {
			zap.L().Error("hub: "+TipoEventoHub+" falhou",
				zap.String("pos_venda_id", id.String()), zap.Error(err))
		}
	}()
}

// AvisarHub emite a ficha de um pós-venda enviado. Exportado para o Service
// (fim do envio) — as outras duas causas (primeira abertura, revogação) saem
// do próprio repositório.
func (r *Repo) AvisarHub(id uuid.UUID) { r.avisarHub(id) }

// ── A ficha do pós-venda PRÓPRIO ────────────────────────────────────────────

// fichaSQL monta a ficha de pós-venda ENVIADO. As três contas que a spec manda
// não reinventar:
//
//   - aberturas = as de listItems (COUNT dos destinatários; abriram = opened_at
//     preenchido, revogados incluídos — é o que a lista mostra);
//   - periodo = MIN(period_from)..MAX(period_to) dos blocos, como a lista;
//   - atualizadoEm = o instante da última mudança que a ficha enxerga. O
//     post_sale_reports.updated_at só anda no envio; abrir e revogar mexem nos
//     DESTINATÁRIOS, então entram no GREATEST — sem isso a abertura sairia com o
//     mesmo `atualizadoEm` do envio e o hub a ignoraria como "mais velha".
//     Determinístico (nunca now()): a conferência diária remonta a mesma ficha.
const fichaSQL = `
SELECT r.id::text, r.client_id::text, r.title, r.created_at, r.sent_at,
       COALESCE((SELECT json_agg(json_build_object('id', c.id::text, 'nome', c.name, 'codigo', c.hub_code)
                                 ORDER BY b.position, b.id)
                   FROM post_sale_report_campaigns b
                   JOIN campaigns c ON c.id = b.campaign_id
                  WHERE b.report_id = r.id), '[]'::json),
       (SELECT MIN(b.period_from) FROM post_sale_report_campaigns b WHERE b.report_id = r.id),
       (SELECT MAX(b.period_to)   FROM post_sale_report_campaigns b WHERE b.report_id = r.id),
       (SELECT COUNT(*) FROM post_sale_report_recipients p WHERE p.report_id = r.id)::int,
       (SELECT COUNT(*) FROM post_sale_report_recipients p
         WHERE p.report_id = r.id AND p.opened_at IS NOT NULL)::int,
       GREATEST(r.updated_at, r.sent_at,
                (SELECT MAX(GREATEST(p.created_at, p.opened_at, p.revoked_at))
                   FROM post_sale_report_recipients p WHERE p.report_id = r.id))
  FROM post_sale_reports r
 WHERE r.status = 'sent' AND r.sent_at IS NOT NULL`

func scanFicha(row pgx.Row, baseURL string) (*Ficha, error) {
	var (
		f                    Ficha
		criado, enviado, atu time.Time
		campanhas            []byte
		de, ate              *time.Time
	)
	if err := row.Scan(&f.ID, &f.ClienteID, &f.Titulo, &criado, &enviado, &campanhas,
		&de, &ate, &f.Aberturas.Total, &f.Aberturas.Abriram, &atu); err != nil {
		return nil, err
	}
	f.Meios = []string{MeioRadio} // o E-monitor só tem rádio
	f.Campanhas = []FichaCampanha{}
	if err := json.Unmarshal(campanhas, &f.Campanhas); err != nil {
		return nil, fmt.Errorf("postsale: campanhas da ficha: %w", err)
	}
	if de != nil && ate != nil {
		f.Periodo = &FichaPeriodo{De: de.Format("2006-01-02"), Ate: ate.Format("2006-01-02")}
	}
	f.CriadoEm = criado.UTC().Format(FormatoISO)
	f.EnviadoEm = enviado.UTC().Format(FormatoISO)
	f.AtualizadoEm = atu.UTC().Format(FormatoISO)
	f.Link = baseURL + "/admin/pos-venda/" + f.ID
	return &f, nil
}

// fichaDe devolve a ficha de UM pós-venda enviado; ErrNotFound para rascunho
// ou id inexistente.
func (r *Repo) fichaDe(ctx context.Context, id uuid.UUID, baseURL string) (*Ficha, error) {
	f, err := scanFicha(r.pool.QueryRow(ctx, fichaSQL+` AND r.id = $1`, id), baseURL)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return f, err
}

// FichaDe é fichaDe com a base de link configurada em SetHub.
func (r *Repo) FichaDe(ctx context.Context, id uuid.UUID) (*Ficha, error) {
	return r.fichaDe(ctx, id, r.baseURL())
}

func (r *Repo) baseURL() string {
	if r.aviso != nil {
		return r.aviso.baseURL
	}
	return ""
}

// FichasEnviadas é a página do `GET /hub/pos-vendas` (§4.3): só os pós-vendas
// PRÓPRIOS já enviados — rascunho nunca atravessa (D2) e o espelho vindo do hub
// nunca volta ao hub (não está nesta tabela). Cursor por id, como o /hub/users:
// duas fichas no mesmo instante fariam a paginação por data pular ou repetir
// linha, e numa conferência pular linha é o defeito que ela existe para achar.
//
// Devolve o próximo cursor (nil na última página).
func (r *Repo) FichasEnviadas(ctx context.Context, limite int, cursor string) ([]Ficha, *string, error) {
	if limite <= 0 {
		limite = 200
	}
	sql := fichaSQL
	args := []any{}
	if cursor != "" {
		id, err := uuid.Parse(cursor)
		if err != nil {
			return nil, nil, ErrCursorInvalido
		}
		sql += ` AND r.id > $1`
		args = append(args, id)
	}
	// Um a mais só para saber se há próxima página, sem COUNT.
	sql += fmt.Sprintf(` ORDER BY r.id LIMIT %d`, limite+1)
	base := r.baseURL()
	rows, err := r.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("postsale: fichas: %w", err)
	}
	defer rows.Close()
	out := []Ficha{}
	for rows.Next() {
		f, err := scanFicha(rows, base)
		if err != nil {
			return nil, nil, fmt.Errorf("postsale: ficha: %w", err)
		}
		out = append(out, *f)
	}
	// Erro no meio da varredura devolveria página TRUNCADA se ignorado, e a
	// conferência concluiria que o que faltou sumiu.
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("postsale: fichas: %w", err)
	}
	var proximo *string
	if len(out) > limite {
		out = out[:limite]
		p := out[len(out)-1].ID
		proximo = &p
	}
	return out, proximo, nil
}

// ── O espelho (§6) ──────────────────────────────────────────────────────────

// OrigemHub é a origem das fichas espelhadas.
const OrigemHub = "hub"

// GravarEspelho grava a ficha que a origem mandou. clientID é o cliente DAQUI
// (já traduzido por clients.hub_id pelo receptor).
//
// Devolve gravou=false quando a ficha não é mais nova que a guardada: "mais
// velha" é descartada e "igual" é idempotente (não regrava, nem mexe em
// updated_at). O WHERE do DO UPDATE faz a comparação no banco — ler, comparar e
// gravar em três passos deixaria dois eventos concorrentes se atropelarem.
func (r *Repo) GravarEspelho(ctx context.Context, origem string, f Ficha, clientID uuid.UUID) (bool, error) {
	if err := f.Validar(); err != nil {
		return false, err
	}
	criado, _ := time.Parse(time.RFC3339, f.CriadoEm)
	enviado, _ := time.Parse(time.RFC3339, f.EnviadoEm)
	atu, _ := time.Parse(time.RFC3339, f.AtualizadoEm)
	var de, ate any
	if f.Periodo != nil {
		de, ate = f.Periodo.De, f.Periodo.Ate
	}
	campanhas, err := json.Marshal(f.Campanhas)
	if err != nil {
		return false, err
	}
	tag, err := r.pool.Exec(ctx, `
INSERT INTO post_sale_mirrors
       (origin, origin_id, client_id, title, media, campaigns, period_from, period_to,
        origin_created_at, sent_at, recipients, opened, link, origin_updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7::date, $8::date, $9, $10, $11, $12, $13, $14)
ON CONFLICT (origin, origin_id) DO UPDATE SET
       client_id = EXCLUDED.client_id, title = EXCLUDED.title, media = EXCLUDED.media,
       campaigns = EXCLUDED.campaigns, period_from = EXCLUDED.period_from,
       period_to = EXCLUDED.period_to, origin_created_at = EXCLUDED.origin_created_at,
       sent_at = EXCLUDED.sent_at, recipients = EXCLUDED.recipients,
       opened = EXCLUDED.opened, link = EXCLUDED.link,
       origin_updated_at = EXCLUDED.origin_updated_at
 WHERE post_sale_mirrors.origin_updated_at < EXCLUDED.origin_updated_at`,
		origem, f.ID, clientID, f.Titulo, f.Meios, campanhas, de, ate,
		criado, enviado, f.Aberturas.Total, f.Aberturas.Abriram, f.Link, atu)
	if err != nil {
		return false, fmt.Errorf("postsale: gravar espelho: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

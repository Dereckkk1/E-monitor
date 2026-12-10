package handlers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"radiocheck/internal/acoes"
	"radiocheck/internal/hub"
	"radiocheck/internal/users"
)

// Testes do `user.upsert` que CRIA e leva a carteira — spec do hub
// 2026-12-10-sync-usuarios-hub-emonitor. Os helpers (poolDeTeste, criaUsuario,
// criaClienteCom, pedidoSync, hubConfigurado) vivem em hubsync_test.go e
// hubsync_upsert_test.go.

type respUsuario struct {
	OK                bool    `json:"ok"`
	ExternalID        *string `json:"externalId"`
	Acao              string  `json:"acao"`
	Motivo            string  `json:"motivo"`
	ClientesIgnorados *int    `json:"clientesIgnorados"`
}

// upsertUsuarioEvento manda um user.upsert e devolve a resposta decodificada.
func upsertUsuarioEvento(t *testing.T, h *HubSyncHandler, data string) respUsuario {
	t.Helper()
	rec, req := pedidoSync(`{"eventId":"`+uuid.NewString()+`","event":"user.upsert","data":`+data+`}`, chaveDeTeste)
	h.Receive(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var r respUsuario
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
	require.True(t, r.OK)
	return r
}

// criaViewer insere um cliente (viewer) com a carteira dada; o trigger da 0062
// põe o principal em user_clients.
func criaViewer(t *testing.T, ctx context.Context, pool *pgxpool.Pool, hubID *string, clientes ...string) (uuid.UUID, string) {
	t.Helper()
	email := "v" + uuid.NewString()[:8] + "@cliente.com"
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash, role, client_id, name, hub_id, is_active)
		 VALUES ($1, 'x', 'viewer', $2, 'Viewer Local', $3, TRUE) RETURNING id`,
		email, clientes[0], hubID).Scan(&id))
	for _, c := range clientes[1:] {
		_, err := pool.Exec(ctx, `INSERT INTO user_clients (user_id, client_id) VALUES ($1,$2)`, id, c)
		require.NoError(t, err)
	}
	return id, email
}

func carteiraDe(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) []string {
	t.Helper()
	rows, err := pool.Query(ctx, `SELECT client_id::text FROM user_clients WHERE user_id=$1 ORDER BY 1`, id)
	require.NoError(t, err)
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var c string
		require.NoError(t, rows.Scan(&c))
		out = append(out, c)
	}
	return out
}

func contaUsuarios(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n))
	return n
}

func setUpdatedAt(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID, ts string) {
	t.Helper()
	_, err := pool.Exec(ctx, `UPDATE users SET updated_at=$2::timestamptz WHERE id=$1`, id, ts)
	require.NoError(t, err)
}

func updatedAtDe(t *testing.T, ctx context.Context, pool *pgxpool.Pool, id uuid.UUID) time.Time {
	t.Helper()
	var ts time.Time
	require.NoError(t, pool.QueryRow(ctx, `SELECT updated_at FROM users WHERE id=$1`, id).Scan(&ts))
	return ts.UTC()
}

// hubContador é um "hub" HTTP que conta o que o E-monitor emite para ele.
type hubContador struct {
	srv  *httptest.Server
	mu   sync.Mutex
	tipo []string
}

func novoHubContador(t *testing.T) *hubContador {
	t.Helper()
	c := &hubContador{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var env struct {
			Tipo string `json:"tipo"`
		}
		_ = json.Unmarshal(b, &env)
		c.mu.Lock()
		c.tipo = append(c.tipo, env.Tipo)
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *hubContador) cliente() *hub.Client { return hub.New(c.srv.URL, chaveDeTeste) }
func (c *hubContador) tipos() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string{}, c.tipo...)
}

// ── 1) Casamento ────────────────────────────────────────────────────────────

func TestUserUpsert_CasaPorHubIdPrimeiro(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, nil)
	hid := "hu-1"
	id, email := criaViewer(t, ctx, pool, &hid, c1)
	h := NewHubSyncHandler(pool, hubConfigurado())

	// E-mail DIFERENTE no evento: o hub_id manda.
	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"outro@x.com","name":"Nome do Hub","level":"client"}`)
	require.Equal(t, acaoAtualizado, r.Acao)
	require.Equal(t, id.String(), *r.ExternalID)
	var nome, em string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name,email FROM users WHERE id=$1`, id).Scan(&nome, &em))
	require.Equal(t, "Nome do Hub", nome)
	require.Equal(t, email, em, "o e-mail nunca é reescrito pelo evento")
}

func TestUserUpsert_CasaPorEmailSemDiferenciarCaixaComTrimEGravaHubId(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, nil)
	id, email := criaViewer(t, ctx, pool, nil, c1)
	h := NewHubSyncHandler(pool, hubConfigurado())

	// Caixa alta e espaços em volta.
	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-9","email":"  `+upper(email)+` ","name":"X","level":"client"}`)
	require.Equal(t, acaoAtualizado, r.Acao)
	require.Equal(t, id.String(), *r.ExternalID)
	var hid *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT hub_id FROM users WHERE id=$1`, id).Scan(&hid))
	require.NotNil(t, hid)
	require.Equal(t, "hu-9", *hid)
	require.Equal(t, 1, contaUsuarios(t, ctx, pool), "casou, não duplicou")
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'a' && c <= 'z' {
			b[i] = c - 32
		}
	}
	return string(b)
}

func TestUserUpsert_NaoCasaPorEmailComContaJaVinculadaAOutroHub(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	outro := "hu-OUTRO"
	id, email := criaViewer(t, ctx, pool, &outro, c1)
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h,
		`{"hubUserId":"hu-NOVO","email":"`+email+`","name":"Roubo","level":"client","clients":[{"hubClientId":"hc-1"}]}`)
	// Não rouba o vínculo e também não cria (o e-mail já é de outra conta).
	require.Equal(t, acaoIgnorado, r.Acao)
	require.Equal(t, "email_taken", r.Motivo)
	var hid string
	require.NoError(t, pool.QueryRow(ctx, `SELECT hub_id FROM users WHERE id=$1`, id).Scan(&hid))
	require.Equal(t, "hu-OUTRO", hid)
	require.Equal(t, 1, contaUsuarios(t, ctx, pool))
}

func strp(s string) *string { return &s }

// ── 2) Criação silenciosa ───────────────────────────────────────────────────

func TestUserUpsert_CriaClienteEmSilencio(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"Nova.Pessoa@Cliente.com ","name":"Nova Pessoa",`+
		`"phone":"11988887777","active":true,"level":"client","clients":[{"hubClientId":"hc-1"}]}`)
	require.Equal(t, acaoCriado, r.Acao)
	require.NotNil(t, r.ExternalID)

	var email, nome, role, hash string
	var phone, hid *string
	var ativo bool
	var cid uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT email,name,role,password_hash,phone,hub_id,is_active,client_id FROM users WHERE id=$1`, *r.ExternalID).
		Scan(&email, &nome, &role, &hash, &phone, &hid, &ativo, &cid))
	require.Equal(t, "nova.pessoa@cliente.com", email)
	require.Equal(t, "Nova Pessoa", nome)
	require.Equal(t, "viewer", role)
	require.Equal(t, "11988887777", *phone)
	require.Equal(t, "hu-1", *hid)
	require.True(t, ativo)
	require.Equal(t, c1, cid.String())
	require.Equal(t, []string{c1}, carteiraDe(t, ctx, pool, uuid.MustParse(*r.ExternalID)))
	// Senha inutilizável: um bcrypt válido de um valor que ninguém conhece.
	_, err := bcrypt.Cost([]byte(hash))
	require.NoError(t, err)
	for _, chute := range []string{"", "x", "password", "123456789012", "Nova Pessoa", email} {
		require.Error(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte(chute)))
	}
}

func TestUserUpsert_CriaInativoQuandoOEventoEInativo(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"i@c.com","name":"I","active":false,`+
		`"level":"client","clients":[{"hubClientId":"hc-1"}]}`)
	require.Equal(t, acaoCriado, r.Acao)
	require.False(t, ativoNoBanco(t, ctx, pool, uuid.MustParse(*r.ExternalID)))
}

func TestUserUpsert_SemNomeUsaAParteAntesDaArroba(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"fulana.tal@c.com","level":"client","clients":[{"hubClientId":"hc-1"}]}`)
	require.Equal(t, acaoCriado, r.Acao)
	var nome string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name FROM users WHERE id=$1`, *r.ExternalID).Scan(&nome))
	require.Equal(t, "fulana.tal", nome)
}

func TestUserUpsert_InternoENivelAusenteNaoCriam(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	h := NewHubSyncHandler(pool, hubConfigurado())

	for _, lvl := range []string{`"level":"internal",`, ``} {
		r := upsertUsuarioEvento(t, h, `{`+lvl+`"hubUserId":"hu-1","email":"i@c.com","name":"I","clients":[{"hubClientId":"hc-1"}]}`)
		require.Equal(t, acaoIgnorado, r.Acao)
		require.Nil(t, r.ExternalID)
	}
	require.Equal(t, 0, contaUsuarios(t, ctx, pool), "interno continua nascendo no SSO, não aqui")
}

// ── 3) Carteira ─────────────────────────────────────────────────────────────

func TestUserUpsert_CarteiraTraduzPorHubIdEIgnoraDesconhecidos(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	c2 := criaClienteCom(t, ctx, pool, "C2", nil, strp("hc-2"))
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","name":"A","level":"client","clients":[`+
		`{"hubClientId":"hc-1"},{"hubClientId":"hc-NAO-EXISTE"},{"hubClientId":"hc-2"},{"hubClientId":"hc-2"}]}`)
	require.Equal(t, acaoCriado, r.Acao)
	require.NotNil(t, r.ClientesIgnorados)
	require.Equal(t, 1, *r.ClientesIgnorados, "um desconhecido, e o duplicado não conta")
	require.ElementsMatch(t, []string{c1, c2}, carteiraDe(t, ctx, pool, uuid.MustParse(*r.ExternalID)))
}

func TestUserUpsert_CarteiraSoComDesconhecidosNaoCria(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","name":"A","level":"client","clients":[{"hubClientId":"hc-X"},{"hubClientId":"hc-Y"}]}`)
	require.Equal(t, acaoIgnorado, r.Acao)
	require.Equal(t, "carteira-vazia", r.Motivo)
	require.Equal(t, 2, *r.ClientesIgnorados)
	require.Equal(t, 0, contaUsuarios(t, ctx, pool))
}

func TestUserUpsert_CarteiraDeQuemJaExisteFicaIgualAoTraduzido(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	c2 := criaClienteCom(t, ctx, pool, "C2", nil, strp("hc-2"))
	c3 := criaClienteCom(t, ctx, pool, "C3", nil, strp("hc-3"))
	hid := "hu-1"
	id, _ := criaViewer(t, ctx, pool, &hid, c1, c3)
	h := NewHubSyncHandler(pool, hubConfigurado())

	// O hub diz {c1, c2}: c3 sai, c2 entra (IGUAL, não soma).
	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"x@c.com","level":"client","clients":[{"hubClientId":"hc-1"},{"hubClientId":"hc-2"}]}`)
	require.Equal(t, acaoAtualizado, r.Acao)
	require.ElementsMatch(t, []string{c1, c2}, carteiraDe(t, ctx, pool, id))
}

func TestUserUpsert_CarteiraSoParaViewer_AdminNuncaTem(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	hid := "hu-adm"
	id := criaUsuario(t, ctx, pool, &hid) // admin
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-adm","email":"adm@x.com","name":"Admin Renomeado","level":"client","clients":[{"hubClientId":"hc-1"}]}`)
	require.Equal(t, acaoAtualizado, r.Acao, "nome vale")
	require.Empty(t, carteiraDe(t, ctx, pool, id), "admin e operator nunca têm carteira")
	var role string
	require.NoError(t, pool.QueryRow(ctx, `SELECT role FROM users WHERE id=$1`, id).Scan(&role))
	require.Equal(t, "admin", role, "o hub nunca promove nem rebaixa")
}

// ── 4) Conflito: a última alteração vence; desativar vence sempre ───────────

func TestUserUpsert_EventoMaisVelhoQueOLocalNaoAplicaNada(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	c2 := criaClienteCom(t, ctx, pool, "C2", nil, strp("hc-2"))
	hid := "hu-1"
	id, _ := criaViewer(t, ctx, pool, &hid, c1)
	setUpdatedAt(t, ctx, pool, id, "2026-12-10T12:00:00Z")
	_, err := pool.Exec(ctx, `UPDATE users SET is_active=FALSE, updated_at='2026-12-10T12:00:00Z' WHERE id=$1`, id)
	require.NoError(t, err)
	h := NewHubSyncHandler(pool, hubConfigurado())

	// Evento 1 minuto ANTES do que o local: nada vale (nome, telefone, carteira, reativação).
	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"x@c.com","name":"Velho","phone":"1","active":true,"level":"client",`+
		`"clients":[{"hubClientId":"hc-2"}],"atualizadoEm":"2026-12-10T11:59:00.000Z"}`)
	require.Equal(t, acaoIgnorado, r.Acao)
	require.Equal(t, "local-mais-novo", r.Motivo)
	var nome string
	var phone *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name, phone FROM users WHERE id=$1`, id).Scan(&nome, &phone))
	require.Equal(t, "Viewer Local", nome)
	require.Nil(t, phone)
	require.Equal(t, []string{c1}, carteiraDe(t, ctx, pool, id))
	require.False(t, ativoNoBanco(t, ctx, pool, id), "reativação também é bloqueada")
	_ = c2
}

func TestUserUpsert_EventoMaisNovoQueOLocalAplica(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	c2 := criaClienteCom(t, ctx, pool, "C2", nil, strp("hc-2"))
	hid := "hu-1"
	id, _ := criaViewer(t, ctx, pool, &hid, c1)
	_, err := pool.Exec(ctx, `UPDATE users SET is_active=FALSE, updated_at='2026-12-10T12:00:00Z' WHERE id=$1`, id)
	require.NoError(t, err)
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"x@c.com","name":"Novo","phone":"55","active":true,"level":"client",`+
		`"clients":[{"hubClientId":"hc-2"}],"atualizadoEm":"2026-12-10T12:00:01.000Z"}`)
	require.Equal(t, acaoAtualizado, r.Acao)
	var nome string
	var phone *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name, phone FROM users WHERE id=$1`, id).Scan(&nome, &phone))
	require.Equal(t, "Novo", nome)
	require.Equal(t, "55", *phone)
	require.Equal(t, []string{c2}, carteiraDe(t, ctx, pool, id))
	require.True(t, ativoNoBanco(t, ctx, pool, id))
	// A conta carrega o relógio do hub, não o NOW() do Update.
	require.Equal(t, "2026-12-10T12:00:01Z", updatedAtDe(t, ctx, pool, id).Format(time.RFC3339))
}

func TestUserUpsert_DesativarVenceSempre_MesmoComOLocalMaisNovo(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	hid := "hu-1"
	id, _ := criaViewer(t, ctx, pool, &hid, c1)
	setUpdatedAt(t, ctx, pool, id, "2026-12-10T12:00:00Z")
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"x@c.com","name":"Nao Vale","active":false,"level":"client",`+
		`"atualizadoEm":"2026-12-10T11:00:00.000Z"}`)
	require.Equal(t, acaoAtualizado, r.Acao)
	require.False(t, ativoNoBanco(t, ctx, pool, id), "active:false SEMPRE é aplicado")
	var nome string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name FROM users WHERE id=$1`, id).Scan(&nome))
	require.Equal(t, "Viewer Local", nome, "mas o nome, com o local mais novo, não")
	require.Equal(t, "2026-12-10T12:00:00Z", updatedAtDe(t, ctx, pool, id).Format(time.RFC3339),
		"desativar sobre o local mais novo não rejuvenesce nem envelhece a conta")
}

func TestUserUpsert_ReaplicarOMesmoEventoEIdempotente(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	h := NewHubSyncHandler(pool, hubConfigurado())
	ev := `{"hubUserId":"hu-1","email":"a@c.com","name":"A","level":"client","clients":[{"hubClientId":"hc-1"}],"atualizadoEm":"2026-12-10T12:00:00.000Z"}`

	r1 := upsertUsuarioEvento(t, h, ev)
	require.Equal(t, acaoCriado, r1.Acao)
	r2 := upsertUsuarioEvento(t, h, ev)
	require.Equal(t, acaoIgnorado, r2.Acao)
	require.Equal(t, "sem-mudanca", r2.Motivo)
	require.Equal(t, *r1.ExternalID, *r2.ExternalID)
	require.Equal(t, 1, contaUsuarios(t, ctx, pool))
}

// ── 5) Anti-eco ─────────────────────────────────────────────────────────────

func TestUserUpsert_AntiEco_NadaAplicadoPeloReceptorVoltaAoHub(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	c2 := criaClienteCom(t, ctx, pool, "C2", nil, strp("hc-2"))
	_ = c1
	_ = c2
	ec := novoHubContador(t)
	h := NewHubSyncHandler(pool, ec.cliente())

	// Cria, edita (nome + carteira), desativa e reativa — tudo pelo receptor.
	upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","name":"A","level":"client","clients":[{"hubClientId":"hc-1"}],"atualizadoEm":"2026-12-10T10:00:00.000Z"}`)
	upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","name":"A2","level":"client","clients":[{"hubClientId":"hc-1"},{"hubClientId":"hc-2"}],"atualizadoEm":"2026-12-10T10:01:00.000Z"}`)
	upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","active":false,"level":"client","atualizadoEm":"2026-12-10T10:02:00.000Z"}`)
	upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","active":true,"level":"client","atualizadoEm":"2026-12-10T10:03:00.000Z"}`)

	time.Sleep(400 * time.Millisecond) // a emissão, se existisse, é em goroutine
	require.Empty(t, ec.tipos(), "o receptor aplicou 4 eventos e NÃO pode ter emitido nenhum")

	// Controle positivo (o contador funciona e a mesma edição, feita por um admin
	// pela ação normal, EMITE): sem isto o teste acima passaria com o hub quebrado.
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM users WHERE hub_id='hu-1'`).Scan(&id))
	svc := &acoes.Servico{Usuarios: users.NewRepo(pool), Hub: ec.cliente(), EmSegundoPlano: func(f func()) { f() }}
	nome := "Editado por admin"
	_, err := svc.EditarUsuario(ctx, id, acoes.EdicaoUsuario{Nome: &nome})
	require.NoError(t, err)
	require.Equal(t, []string{"usuario.upsert"}, ec.tipos())
}

// ── 6) Nenhum e-mail, nunca ─────────────────────────────────────────────────

func TestUserUpsert_NaoMandaEmailNemEnfileiraNada(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	criaClienteCom(t, ctx, pool, "C1", nil, strp("hc-1"))
	ec := novoHubContador(t)
	h := NewHubSyncHandler(pool, ec.cliente())
	// Os lugares onde um e-mail do E-monitor deixaria rastro: o convite de
	// boas-vindas (a senha cifrada + o status do envio), o pós-venda (relatório e
	// destinatários) e o log de notificações. Contagem ANTES e DEPOIS.
	tabelas := []string{"user_welcome_invites", "post_sale_reports", "post_sale_report_recipients", "notification_log"}
	antes := map[string]int{}
	for _, tabela := range tabelas {
		antes[tabela] = contaTabela(t, ctx, pool, tabela)
	}

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","name":"A","level":"client","clients":[{"hubClientId":"hc-1"}]}`)
	require.Equal(t, acaoCriado, r.Acao)
	upsertUsuarioEvento(t, h, `{"hubUserId":"hu-1","email":"a@c.com","name":"B","level":"client","clients":[{"hubClientId":"hc-1"}]}`)

	for _, tabela := range tabelas {
		require.Equal(t, antes[tabela], contaTabela(t, ctx, pool, tabela),
			"%s não pode crescer: a sincronização nunca manda e-mail", tabela)
	}
	// E o viewer criado não opta por nenhuma cópia de pós-venda.
	var alerta, posVenda bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT receive_alert_emails, receive_post_sale_emails FROM users WHERE hub_id='hu-1'`).Scan(&alerta, &posVenda))
	require.False(t, alerta)
	require.False(t, posVenda)
	time.Sleep(200 * time.Millisecond)
	require.Empty(t, ec.tipos())
}

func contaTabela(t *testing.T, ctx context.Context, pool *pgxpool.Pool, tabela string) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM `+tabela).Scan(&n), tabela)
	return n
}

// `users.updated_at` é o relógio da regra da última alteração e o `atualizadoEm`
// emitido ao hub: só pode andar com mudança de PERFIL, carteira ou ativo. Login,
// troca de senha e vínculo com o hub não são isso.
func TestUpdatedAt_NaoAndaComLoginSenhaNemVinculo(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, nil)
	id, _ := criaViewer(t, ctx, pool, nil, c1)
	setUpdatedAt(t, ctx, pool, id, "2026-12-10T12:00:00Z")
	repo := users.NewRepo(pool)
	quando := func() string { return updatedAtDe(t, ctx, pool, id).Format(time.RFC3339) }

	require.NoError(t, repo.TouchLastLogin(ctx, id))
	require.Equal(t, "2026-12-10T12:00:00Z", quando(), "login")
	require.NoError(t, repo.SetPassword(ctx, id, "hash"))
	require.Equal(t, "2026-12-10T12:00:00Z", quando(), "troca de senha")
	require.NoError(t, repo.SetHubID(ctx, id, "hu-1"))
	require.Equal(t, "2026-12-10T12:00:00Z", quando(), "vínculo com o hub")

	h := NewHubSyncHandler(pool, hubConfigurado())
	rec, req := pedidoSync(`{"eventId":"s1","event":"user.password_changed","data":{"hubUserId":"hu-1","password":"umaSenhaLonga123"}}`, chaveDeTeste)
	h.Receive(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "2026-12-10T12:00:00Z", quando(), "senha vinda do hub")
}

// O banco pode ter e-mail com maiúsculas (contas antigas, inseridas por fora):
// o casamento tem de comparar dos DOIS lados sem diferenciar caixa.
func TestUserUpsert_CasaPorEmailQueNoBancoTemMaiusculas(t *testing.T) {
	ctx, pool := poolDeTeste(t)
	c1 := criaClienteCom(t, ctx, pool, "C1", nil, nil)
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx,
		`INSERT INTO users (email, password_hash, role, client_id, name, is_active)
		 VALUES ('Misto.Caso@Cliente.com', 'x', 'viewer', $1, 'Misto', TRUE) RETURNING id`, c1).Scan(&id))
	h := NewHubSyncHandler(pool, hubConfigurado())

	r := upsertUsuarioEvento(t, h, `{"hubUserId":"hu-m","email":"misto.caso@cliente.com","name":"Misto 2","level":"client"}`)
	require.Equal(t, acaoAtualizado, r.Acao)
	require.Equal(t, id.String(), *r.ExternalID)
	require.Equal(t, 1, contaUsuarios(t, ctx, pool))
}

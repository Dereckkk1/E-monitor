package acoes

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"radiocheck/internal/catalog"
	"radiocheck/internal/hub"
)

// hubFalso é o AvisoHub que só anota o que foi emitido (tipo + JSON do dados).
type hubFalso struct {
	mu      sync.Mutex
	eventos []eventoFalso
}

type eventoFalso struct {
	Tipo  string
	Dados map[string]any
}

func (h *hubFalso) Configured() bool { return true }
func (h *hubFalso) Emitir(_ context.Context, tipo string, dados any) error {
	b, _ := json.Marshal(dados)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	h.mu.Lock()
	h.eventos = append(h.eventos, eventoFalso{Tipo: tipo, Dados: m})
	h.mu.Unlock()
	return nil
}
func (h *hubFalso) EmitirComResposta(ctx context.Context, tipo string, dados any) (*hub.RespostaEvento, error) {
	return nil, h.Emitir(ctx, tipo, dados)
}
func (h *hubFalso) ConferirCodigo(context.Context, string) (*hub.CampanhaDoHub, error) {
	return nil, nil
}

func (h *hubFalso) tipos() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := []string{}
	for _, e := range h.eventos {
		out = append(out, e.Tipo)
	}
	return out
}

func (h *hubFalso) ultimo(t *testing.T) eventoFalso {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	require.NotEmpty(t, h.eventos, "o hub não recebeu nada")
	return h.eventos[len(h.eventos)-1]
}

// srvComHub é o srvUsuarios com o hub falso e o segundo plano síncrono.
func srvComHub(t *testing.T) (context.Context, *Servico, *hubFalso, uuid.UUID, uuid.UUID) {
	t.Helper()
	ctx, srv, a, b := srvUsuarios(t)
	h := &hubFalso{}
	srv.Hub = h
	srv.EmSegundoPlano = sincrono
	return ctx, srv, h, a, b
}

func criaViewer(t *testing.T, ctx context.Context, srv *Servico, carteira ...uuid.UUID) (string, uuid.UUID) {
	t.Helper()
	email := emailUnico()
	u, _, err := srv.CriarUsuario(ctx, EntradaUsuario{
		Email: email, Senha: senhaBoa, Nome: "Cli Ente", Papel: "client", ClienteIDs: carteira,
	})
	require.NoError(t, err)
	return email, u.ID
}

func TestUsuarioHub_CriarViewerEmiteUpsertComOContrato(t *testing.T) {
	ctx, srv, h, a, b := srvComHub(t)
	tel := "11999990000"
	email := emailUnico()
	u, _, err := srv.CriarUsuario(ctx, EntradaUsuario{
		Email: email, Senha: senhaBoa, Nome: "Maria", Telefone: &tel, Papel: "client", ClienteIDs: []uuid.UUID{a, b},
	})
	require.NoError(t, err)

	require.Equal(t, []string{"usuario.upsert"}, h.tipos())
	d := h.ultimo(t).Dados
	// O envelope do contrato: { eventId, emitidoEm, usuario: {...} }.
	require.NotEmpty(t, d["eventId"])
	require.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`, d["emitidoEm"])
	usr, _ := d["usuario"].(map[string]any)
	require.Equal(t, u.ID.String(), usr["id"])
	require.Contains(t, usr, "hubId")
	require.Nil(t, usr["hubId"], "conta criada aqui ainda não tem vínculo: hubId viaja nulo")
	require.Equal(t, email, usr["email"])
	require.Equal(t, "Maria", usr["nome"])
	require.Equal(t, tel, usr["telefone"])
	require.Equal(t, true, usr["ativo"])
	require.Equal(t, "viewer", usr["papel"])
	require.ElementsMatch(t, []any{a.String(), b.String()}, usr["clientes"])
	require.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`, usr["atualizadoEm"])
	// Só estas chaves, nenhuma a mais (a senha, por exemplo).
	require.Len(t, usr, 9)
}

func TestUsuarioHub_TelefoneAusenteViajaNulo(t *testing.T) {
	ctx, srv, h, a, _ := srvComHub(t)
	criaViewer(t, ctx, srv, a)
	usr, _ := h.ultimo(t).Dados["usuario"].(map[string]any)
	require.Contains(t, usr, "telefone")
	require.Nil(t, usr["telefone"])
}

func TestUsuarioHub_AdminNuncaEmite(t *testing.T) {
	ctx, srv, h, _, _ := srvComHub(t)
	u, _, err := srv.CriarUsuario(ctx, EntradaUsuario{Email: emailUnico(), Senha: senhaBoa, Nome: "Adm", Papel: "admin"})
	require.NoError(t, err)
	nome := "Adm 2"
	_, err = srv.EditarUsuario(ctx, u.ID, EdicaoUsuario{Nome: &nome})
	require.NoError(t, err)
	f := false
	_, err = srv.EditarUsuario(ctx, u.ID, EdicaoUsuario{Ativo: &f})
	require.NoError(t, err)
	require.Empty(t, h.tipos(), "interno nunca sai daqui")
}

func TestUsuarioHub_EditarEmiteUpsertComACarteiraNova(t *testing.T) {
	ctx, srv, h, a, b := srvComHub(t)
	_, id := criaViewer(t, ctx, srv, a)

	nova := []uuid.UUID{a, b}
	_, err := srv.EditarUsuario(ctx, id, EdicaoUsuario{ClienteIDs: &nova})
	require.NoError(t, err)

	require.Equal(t, []string{"usuario.upsert", "usuario.upsert"}, h.tipos())
	usr, _ := h.ultimo(t).Dados["usuario"].(map[string]any)
	require.ElementsMatch(t, []any{a.String(), b.String()}, usr["clientes"])
}

func TestUsuarioHub_DesativarEmiteDesativar_ReativarEmiteUpsert(t *testing.T) {
	ctx, srv, h, a, _ := srvComHub(t)
	email, id := criaViewer(t, ctx, srv, a)

	f, tr := false, true
	_, err := srv.EditarUsuario(ctx, id, EdicaoUsuario{Ativo: &f})
	require.NoError(t, err)
	ev := h.ultimo(t)
	require.Equal(t, "usuario.desativar", ev.Tipo)
	usr, _ := ev.Dados["usuario"].(map[string]any)
	// Contrato exato: { eventId, emitidoEm, usuario: { id, hubId|null, email } }.
	require.Equal(t, map[string]any{"id": id.String(), "hubId": nil, "email": email}, usr)
	require.NotEmpty(t, ev.Dados["eventId"])
	require.NotEmpty(t, ev.Dados["emitidoEm"])

	_, err = srv.EditarUsuario(ctx, id, EdicaoUsuario{Ativo: &tr})
	require.NoError(t, err)
	ev = h.ultimo(t)
	require.Equal(t, "usuario.upsert", ev.Tipo)
	usr, _ = ev.Dados["usuario"].(map[string]any)
	require.Equal(t, true, usr["ativo"])
}

func TestUsuarioHub_HubIdViajaQuandoVinculado(t *testing.T) {
	ctx, srv, h, a, _ := srvComHub(t)
	_, id := criaViewer(t, ctx, srv, a)
	_, err := srv.Usuarios.Get(ctx, id)
	require.NoError(t, err)
	require.NoError(t, srv.Usuarios.SetHubID(ctx, id, "hub-u-1"))

	nome := "Outro Nome"
	_, err = srv.EditarUsuario(ctx, id, EdicaoUsuario{Nome: &nome})
	require.NoError(t, err)
	usr, _ := h.ultimo(t).Dados["usuario"].(map[string]any)
	require.Equal(t, "hub-u-1", usr["hubId"])
}

// ── Anti-eco ────────────────────────────────────────────────────────────────

func TestUsuarioHub_AntiEco_ContextoSemEcoNaoEmite(t *testing.T) {
	ctx, srv, h, a, b := srvComHub(t)
	semEcoCtx := ComSemEco(ctx)

	// Criar, editar (nome + carteira) e desativar, tudo "vindo do hub".
	u, _, err := srv.CriarUsuario(semEcoCtx, EntradaUsuario{
		Email: emailUnico(), Senha: senhaBoa, Nome: "Do Hub", Papel: "client", ClienteIDs: []uuid.UUID{a},
	})
	require.NoError(t, err)
	nome := "Do Hub 2"
	nova := []uuid.UUID{a, b}
	_, err = srv.EditarUsuario(semEcoCtx, u.ID, EdicaoUsuario{Nome: &nome, ClienteIDs: &nova})
	require.NoError(t, err)
	f := false
	_, err = srv.EditarUsuario(semEcoCtx, u.ID, EdicaoUsuario{Ativo: &f})
	require.NoError(t, err)

	require.Empty(t, h.tipos(), "o que o receptor do hub aplica NUNCA volta ao hub")

	// E a mesma edição, sem a marca, EMITE: a proteção é a marca, não o acaso.
	t2 := true
	_, err = srv.EditarUsuario(ctx, u.ID, EdicaoUsuario{Ativo: &t2})
	require.NoError(t, err)
	require.Equal(t, []string{"usuario.upsert"}, h.tipos())
}

func TestUsuarioHub_SemHubConfiguradoNaoQuebra(t *testing.T) {
	ctx, srv, _, a, _ := srvComHub(t)
	srv.Hub = nil
	_, _ = criaViewer(t, ctx, srv, a) // não pode dar panic nem erro
}

// ── cliente.upsert também na edição ─────────────────────────────────────────

func TestEditarCliente_EmiteClienteUpsertComOMesmoFormatoDaCriacao(t *testing.T) {
	ctx, srv, h, a, _ := srvComHub(t)

	cidade, uf := "Porto Alegre", "RS"
	out, err := srv.EditarCliente(ctx, a, catalog.UpdateClientInput{Name: "Nome Editado", City: &cidade, State: &uf})
	require.NoError(t, err)

	require.Equal(t, []string{"cliente.upsert"}, h.tipos())
	d := h.ultimo(t).Dados
	// Mesmas chaves do payload da criação (upsertDoCliente).
	require.Equal(t, out.ID.String(), d["idNaPlataforma"])
	require.Equal(t, "Nome Editado", d["nome"])
	require.Equal(t, "Porto Alegre", d["cidade"])
	require.Equal(t, "RS", d["uf"])
}

func TestCriarCliente_ContinuaEmitindo(t *testing.T) {
	ctx, srv, h, _, _ := srvComHub(t)
	_, err := srv.CriarCliente(ctx, catalog.CreateClientInput{Name: "Novo " + uuid.NewString()[:6]})
	require.NoError(t, err)
	require.Equal(t, []string{"cliente.upsert"}, h.tipos())
}

// Mesmo com um emissor de boas-vindas PLUGADO, a criação que veio do hub e não
// pediu convite nunca o aciona: a sincronização não manda e-mail.
func TestUsuarioHub_CriacaoDoHubNaoAcionaOEmissorDeBoasVindas(t *testing.T) {
	ctx, srv, _, a, _ := srvComHub(t)
	em := &emissorFalso{resposta: &BoasVindas{EmailStatus: "sent"}}
	srv.BoasVindas = em

	_, bv, err := srv.CriarUsuario(ComSemEco(ctx), EntradaUsuario{
		Email: emailUnico(), Senha: senhaBoa, Nome: "Do Hub", Papel: "client", ClienteIDs: []uuid.UUID{a},
		EnviarBoasVindas: false,
	})
	require.NoError(t, err)
	require.Nil(t, bv)
	require.Equal(t, 0, em.chamadas)
}

func TestUsuarioHub_ApagarViewerEmiteDesativar(t *testing.T) {
	ctx, srv, h, a, _ := srvComHub(t)
	email, id := criaViewer(t, ctx, srv, a)

	require.NoError(t, srv.ApagarUsuario(ctx, id))

	ev := h.ultimo(t)
	require.Equal(t, "usuario.desativar", ev.Tipo)
	usr, _ := ev.Dados["usuario"].(map[string]any)
	require.Equal(t, map[string]any{"id": id.String(), "hubId": nil, "email": email}, usr)

	// Idempotente: apagar de novo não emite outra vez.
	require.Error(t, srv.ApagarUsuario(ctx, id))
	require.Len(t, h.tipos(), 2, "criação + um desativar")
}

func TestUsuarioHub_ApagarAdminOuComSemEcoNaoEmite(t *testing.T) {
	ctx, srv, h, a, _ := srvComHub(t)
	adm, _, err := srv.CriarUsuario(ctx, EntradaUsuario{Email: emailUnico(), Senha: senhaBoa, Nome: "Adm", Papel: "admin"})
	require.NoError(t, err)
	require.NoError(t, srv.ApagarUsuario(ctx, adm.ID))
	_, v := criaViewer(t, ctx, srv, a)
	n := len(h.tipos())
	require.NoError(t, srv.ApagarUsuario(ComSemEco(ctx), v))
	require.Len(t, h.tipos(), n, "admin e anti-eco não emitem")
}

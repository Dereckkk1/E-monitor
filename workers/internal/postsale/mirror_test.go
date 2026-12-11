package postsale

import (
	"context"
	"encoding/json"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

// Espelho de pós-venda — spec do hub 2026-12-10-espelho-pos-venda-hub-emonitor.md.
// Estes testes cobrem as peças do postsale: a ficha (§3), a emissão (§4.1), a
// gravação do espelho e a lista com UNION ALL (§6).

// emissorFalso captura o que a emissão manda, sem HTTP.
type emissorFalso struct {
	mu    sync.Mutex
	tipos []string
	fichs []Ficha
	err   error
}

func (e *emissorFalso) Emitir(_ context.Context, tipo string, dados any) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tipos = append(e.tipos, tipo)
	// Reserializa: o que o hub recebe é JSON, não o tipo Go.
	raw, _ := json.Marshal(dados)
	var env struct {
		PosVenda Ficha `json:"posVenda"`
	}
	_ = json.Unmarshal(raw, &env)
	e.fichs = append(e.fichs, env.PosVenda)
	return e.err
}

func (e *emissorFalso) n() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.tipos)
}

// enviadoComUmDestinatario cria um pós-venda ENVIADO (sem passar pelo Publish,
// que dependeria de S3 e SMTP) com um bloco e um destinatário.
func enviadoComUmDestinatario(t *testing.T, ctx context.Context, repo *Repo, seed scenario, email string) (*Report, Recipient) {
	t.Helper()
	rep, err := repo.CreateDraft(ctx, CreateDraftInput{ClientID: seed.ClientID, Title: "Pós-venda · Cliente Oscar"})
	require.NoError(t, err)
	require.NoError(t, repo.ReplaceBlocks(ctx, rep.ID, []BlockRow{{
		CampaignID: seed.CampaignID, From: date(2026, 6, 5), To: date(2026, 6, 20),
	}}))
	recs, err := repo.CreateRecipients(ctx, rep.ID, []RecipientInput{
		{Email: email, Name: "Pessoa", Token: "tok-" + uuid.NewString()},
	})
	require.NoError(t, err)
	require.NoError(t, repo.MarkSent(ctx, rep.ID, []byte(`{"version":1}`)))
	return rep, recs[0]
}

func comHub(repo *Repo) *emissorFalso {
	e := &emissorFalso{}
	repo.SetHub(e, "https://e-monitor.online/")
	return e
}

// ── §3 a ficha ──────────────────────────────────────────────────────────────

// Contrato: a ficha sai com os NOMES e TIPOS do §3, e só eles.
func TestFicha_ContratoDoParagrafo3(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	comHub(repo)
	rep, _ := enviadoComUmDestinatario(t, ctx, repo, seed, "contrato@empresa.com")
	_, err := pool.Exec(ctx, `UPDATE campaigns SET hub_code = 'EH-AB12CD' WHERE id = $1`, seed.CampaignID)
	require.NoError(t, err)

	f, err := repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)
	raw, err := json.Marshal(f)
	require.NoError(t, err)

	var m map[string]any
	require.NoError(t, json.Unmarshal(raw, &m))
	chaves := make([]string, 0, len(m))
	for k := range m {
		chaves = append(chaves, k)
	}
	sort.Strings(chaves)
	require.Equal(t, []string{"aberturas", "atualizadoEm", "campanhas", "clienteId", "criadoEm",
		"enviadoEm", "id", "link", "meios", "periodo", "titulo"}, chaves, "nem a mais, nem a menos")

	require.Equal(t, rep.ID.String(), m["id"])
	require.Equal(t, seed.ClientID.String(), m["clienteId"])
	require.Equal(t, "Pós-venda · Cliente Oscar", m["titulo"])
	require.Equal(t, []any{"radio"}, m["meios"], "E-monitor manda sempre [radio]")
	require.Equal(t, map[string]any{"de": "2026-06-05", "ate": "2026-06-20"}, m["periodo"])
	require.Equal(t, map[string]any{"abriram": float64(0), "total": float64(1)}, m["aberturas"])
	require.Equal(t, "https://e-monitor.online/admin/pos-venda/"+rep.ID.String(), m["link"],
		"barra final da base não duplica")

	camps := m["campanhas"].([]any)
	require.Len(t, camps, 1)
	c := camps[0].(map[string]any)
	require.Equal(t, seed.CampaignID.String(), c["id"])
	require.NotEmpty(t, c["nome"])
	require.Equal(t, "EH-AB12CD", c["codigo"])

	// Datas com milissegundos e Z, como o toISOString() do JS.
	for _, k := range []string{"criadoEm", "enviadoEm", "atualizadoEm"} {
		s := m[k].(string)
		_, err := time.Parse(FormatoISO, s)
		require.NoError(t, err, "%s = %q", k, s)
	}
	// E a ficha que sai é ACEITA pela validação que o receptor do outro lado
	// também faz: o contrato é um só.
	require.NoError(t, f.Validar())
}

// campanha sem código sai com `codigo: null`, e sem datas, `periodo: null`.
func TestFicha_CodigoNuloEPeriodoNulo(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	rep, _ := enviadoComUmDestinatario(t, ctx, repo, seed, "nulo@empresa.com")

	f, err := repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)
	require.Nil(t, f.Campanhas[0].Codigo)
	raw, _ := json.Marshal(f)
	require.Contains(t, string(raw), `"codigo":null`)

	// Sem bloco nenhum não há datas: periodo é null (não {"de":"","ate":""}).
	_, err = pool.Exec(ctx, `DELETE FROM post_sale_report_campaigns WHERE report_id = $1`, rep.ID)
	require.NoError(t, err)
	f, err = repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)
	require.Nil(t, f.Periodo)
	raw, _ = json.Marshal(f)
	require.Contains(t, string(raw), `"periodo":null`)
	require.Contains(t, string(raw), `"campanhas":[]`)
}

// Rascunho nunca atravessa (D2): não tem ficha.
func TestFicha_RascunhoNaoTemFicha(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	rep, err := repo.CreateDraft(ctx, CreateDraftInput{ClientID: seed.ClientID, Title: "rascunho"})
	require.NoError(t, err)
	_, err = repo.FichaDe(ctx, rep.ID)
	require.ErrorIs(t, err, ErrNotFound)
}

// As aberturas da ficha são a MESMA conta da lista (abriram = opened_at
// preenchido, total = destinatários).
func TestFicha_AberturasBatemComALista(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	rep, rc := enviadoComUmDestinatario(t, ctx, repo, seed, "a@empresa.com")
	_, err := repo.CreateRecipients(ctx, rep.ID, []RecipientInput{
		{Email: "b@empresa.com", Name: "B", Token: "tok-" + uuid.NewString()},
		{Email: "c@empresa.com", Name: "C", Token: "tok-" + uuid.NewString()},
	})
	require.NoError(t, err)
	require.NoError(t, repo.TouchOpen(ctx, rc.ID))

	f, err := repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)
	page, err := repo.List(ctx, ListFilter{ClientID: &seed.ClientID, Status: "sent"})
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, page.Items[0].Opened, f.Aberturas.Abriram)
	require.Equal(t, page.Items[0].Recipients, f.Aberturas.Total)
	require.Equal(t, FichaAberturas{Abriram: 1, Total: 3}, f.Aberturas)
}

// ── §4.1 a emissão ──────────────────────────────────────────────────────────

func TestEmissao_PrimeiraAberturaEmite_SegundaNao(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	em := comHub(repo)
	rep, rc := enviadoComUmDestinatario(t, ctx, repo, seed, "abre@empresa.com")

	require.NoError(t, repo.TouchOpen(ctx, rc.ID))
	repo.AguardarAvisos()
	require.Equal(t, 1, em.n(), "a primeira abertura emite")
	require.Equal(t, TipoEventoHub, em.tipos[0])
	require.Equal(t, rep.ID.String(), em.fichs[0].ID)
	require.Equal(t, 1, em.fichs[0].Aberturas.Abriram)

	require.NoError(t, repo.TouchOpen(ctx, rc.ID))
	repo.AguardarAvisos()
	require.Equal(t, 1, em.n(), "a segunda abertura do MESMO destinatário só mexe em open_count")
}

func TestEmissao_RevogacaoEmiteUmaVez(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	em := comHub(repo)
	_, rc := enviadoComUmDestinatario(t, ctx, repo, seed, "revoga@empresa.com")

	require.NoError(t, repo.RevokeRecipient(ctx, rc.ID, seed.AdminID))
	repo.AguardarAvisos()
	require.Equal(t, 1, em.n())

	// Idempotente: revogar de novo não muda a ficha, então não avisa de novo.
	require.NoError(t, repo.RevokeRecipient(ctx, rc.ID, seed.AdminID))
	repo.AguardarAvisos()
	require.Equal(t, 1, em.n())

	// Destinatário que não existe continua sendo ErrNotFound (comportamento de antes).
	require.ErrorIs(t, repo.RevokeRecipient(ctx, uuid.New(), seed.AdminID), ErrNotFound)
	repo.AguardarAvisos()
	require.Equal(t, 1, em.n())
}

// O `atualizadoEm` anda a cada causa de emissão — senão o hub ignoraria a
// abertura e a revogação como "mais velhas" que o envio.
func TestEmissao_AtualizadoEmAndaComAberturaERevogacao(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	rep, rc := enviadoComUmDestinatario(t, ctx, repo, seed, "relogio@empresa.com")
	antes, err := repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)

	time.Sleep(15 * time.Millisecond)
	require.NoError(t, repo.TouchOpen(ctx, rc.ID))
	aberta, err := repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)
	require.Greater(t, aberta.AtualizadoEm, antes.AtualizadoEm, "ISO com ms e Z ordena como texto")

	time.Sleep(15 * time.Millisecond)
	require.NoError(t, repo.RevokeRecipient(ctx, rc.ID, seed.AdminID))
	revogada, err := repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)
	require.Greater(t, revogada.AtualizadoEm, aberta.AtualizadoEm)

	// Determinístico: remontar sem mudança nenhuma dá a mesma ficha (é o que
	// a conferência diária faz).
	de_novo, err := repo.FichaDe(ctx, rep.ID)
	require.NoError(t, err)
	require.Equal(t, revogada, de_novo)
}

// O fim do envio (Publish) emite a ficha com "abriram 0 de Y" — com os
// destinatários já criados.
func TestEmissao_FimDoEnvioEmiteFichaComOsDestinatarios(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	seedClientUser(t, ctx, pool, seed.ClientID, "um@empresa.com", true)
	seedClientUser(t, ctx, pool, seed.ClientID, "dois@empresa.com", true)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})
	em := comHub(svc.Repo())

	rep := createDraftWithBlock(t, ctx, svc, seed)
	require.Zero(t, em.n(), "rascunho não emite")
	require.NoError(t, svc.SetAssets(ctx, rep.ID, seed.CampaignID, capture()))
	_, err := svc.Publish(ctx, rep.ID)
	require.NoError(t, err)
	svc.Repo().AguardarAvisos()

	require.Equal(t, 1, em.n(), "um envio, um aviso")
	require.Equal(t, rep.ID.String(), em.fichs[0].ID)
	require.Equal(t, FichaAberturas{Abriram: 0, Total: 2}, em.fichs[0].Aberturas)
}

// Abrir o link nunca espera o hub: com o hub TRAVADO, Resolve volta na hora.
func TestEmissao_AbrirOLinkNaoEsperaOHub(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	svc := newTestService(t, pool, &recordingMailer{}, &fakeStore{})
	travado := &emissorTravado{solta: make(chan struct{})}
	svc.Repo().SetHub(travado, "https://e-monitor.online")
	_, rc := enviadoComUmDestinatario(t, ctx, svc.Repo(), seed, "lento@empresa.com")

	feito := make(chan error, 1)
	go func() {
		_, err := svc.Resolve(ctx, rc.Token)
		feito <- err
	}()
	select {
	case err := <-feito:
		require.NoError(t, err)
	case <-time.After(3 * time.Second):
		t.Fatal("Resolve esperou o hub: abrir o link do cliente não pode depender dele")
	}
	close(travado.solta)
	svc.Repo().AguardarAvisos()
}

type emissorTravado struct{ solta chan struct{} }

func (e *emissorTravado) Emitir(ctx context.Context, _ string, _ any) error {
	select {
	case <-e.solta:
	case <-ctx.Done():
	}
	return nil
}

// Hub fora do ar: o erro vai ao log e a operação de origem segue intacta.
func TestEmissao_ErroDoHubNaoQuebraNada(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	em := comHub(repo)
	em.err = context.DeadlineExceeded
	_, rc := enviadoComUmDestinatario(t, ctx, repo, seed, "hubfora@empresa.com")

	require.NoError(t, repo.TouchOpen(ctx, rc.ID))
	require.NoError(t, repo.RevokeRecipient(ctx, rc.ID, seed.AdminID))
	repo.AguardarAvisos()
	require.Equal(t, 2, em.n())
}

// Sem SetHub (hub não configurado) nada emite e nada quebra.
func TestEmissao_SemHubNaoEmiteENaoQuebra(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	_, rc := enviadoComUmDestinatario(t, ctx, repo, seed, "semhub@empresa.com")
	require.NoError(t, repo.TouchOpen(ctx, rc.ID))
	require.NoError(t, repo.RevokeRecipient(ctx, rc.ID, seed.AdminID))
	repo.AguardarAvisos()
}

// ── §6 o espelho: gravação ──────────────────────────────────────────────────

func fichaDoHub(clienteID uuid.UUID, id, atualizado string) Ficha {
	return Ficha{
		ID: id, ClienteID: clienteID.String(), Titulo: "Pós-venda · Do Hub",
		Meios:     []string{"radio", "ooh"},
		Campanhas: []FichaCampanha{{ID: "hubcamp1", Nome: "Cliente Oscar | Novembro", Codigo: ptr("EH-AB12CD")}},
		Periodo:   &FichaPeriodo{De: "2026-11-23", Ate: "2026-11-30"},
		CriadoEm:  "2026-12-08T13:26:14.000Z", EnviadoEm: "2026-12-08T13:27:11.000Z",
		Aberturas: FichaAberturas{Abriram: 2, Total: 6},
		Link:      "https://clientes.emidiastec.com.br/cs/pos-venda/" + id, AtualizadoEm: atualizado,
	}
}

func ptr(s string) *string { return &s }

func contaEspelhos(t *testing.T, ctx context.Context, pool *pgxpool.Pool, clientID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM post_sale_mirrors WHERE client_id = $1`, clientID).Scan(&n))
	return n
}

func TestEspelho_GravaEAtualizaSoSeForMaisNovo(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM post_sale_mirrors WHERE client_id = $1`, seed.ClientID) })

	id := "hub-" + uuid.NewString()[:8]
	novo := fichaDoHub(seed.ClientID, id, "2026-12-08T13:27:11.000Z")
	gravou, err := repo.GravarEspelho(ctx, OrigemHub, novo, seed.ClientID)
	require.NoError(t, err)
	require.True(t, gravou)
	require.Equal(t, 1, contaEspelhos(t, ctx, pool, seed.ClientID))

	var titulo string
	var recips, opened int
	var media []string
	require.NoError(t, pool.QueryRow(ctx,
		`SELECT title, recipients, opened, media FROM post_sale_mirrors WHERE origin_id = $1`, id).
		Scan(&titulo, &recips, &opened, &media))
	require.Equal(t, "Pós-venda · Do Hub", titulo)
	require.Equal(t, []string{"radio", "ooh"}, media)
	require.Equal(t, 6, recips)
	require.Equal(t, 2, opened)

	// Mais NOVO: atualiza.
	mais := novo
	mais.Titulo, mais.Aberturas.Abriram, mais.AtualizadoEm = "Título novo", 5, "2026-12-09T10:00:00.000Z"
	gravou, err = repo.GravarEspelho(ctx, OrigemHub, mais, seed.ClientID)
	require.NoError(t, err)
	require.True(t, gravou)

	// Mais VELHO: ignorado, nada muda.
	velho := novo
	velho.Titulo, velho.AtualizadoEm = "Título velho", "2026-12-07T10:00:00.000Z"
	gravou, err = repo.GravarEspelho(ctx, OrigemHub, velho, seed.ClientID)
	require.NoError(t, err)
	require.False(t, gravou)

	// IGUAL: idempotente, não regrava.
	igual := mais
	igual.Titulo = "Título trocado mas mesmo relógio"
	gravou, err = repo.GravarEspelho(ctx, OrigemHub, igual, seed.ClientID)
	require.NoError(t, err)
	require.False(t, gravou)

	require.NoError(t, pool.QueryRow(ctx, `SELECT title, opened FROM post_sale_mirrors WHERE origin_id = $1`, id).Scan(&titulo, &opened))
	require.Equal(t, "Título novo", titulo)
	require.Equal(t, 5, opened)
	require.Equal(t, 1, contaEspelhos(t, ctx, pool, seed.ClientID), "o mesmo (origin, origin_id) nunca duplica")
}

func TestFicha_Validar_Malformada(t *testing.T) {
	ok := fichaDoHub(uuid.New(), "x1", "2026-12-08T13:27:11.000Z")
	require.NoError(t, ok.Validar())

	casos := map[string]func(f *Ficha){
		"sem id":            func(f *Ficha) { f.ID = "" },
		"sem clienteId":     func(f *Ficha) { f.ClienteID = " " },
		"sem titulo":        func(f *Ficha) { f.Titulo = "" },
		"meios vazio":       func(f *Ficha) { f.Meios = nil },
		"meio desconhecido": func(f *Ficha) { f.Meios = []string{"tv"} },
		"periodo torto":     func(f *Ficha) { f.Periodo = &FichaPeriodo{De: "23/11/2026", Ate: "2026-11-30"} },
		"periodo invertido": func(f *Ficha) { f.Periodo = &FichaPeriodo{De: "2026-12-01", Ate: "2026-11-30"} },
		"criadoEm ruim":     func(f *Ficha) { f.CriadoEm = "ontem" },
		"enviadoEm vazio":   func(f *Ficha) { f.EnviadoEm = "" },
		"atualizadoEm ruim": func(f *Ficha) { f.AtualizadoEm = "x" },
		"aberturas < 0":     func(f *Ficha) { f.Aberturas.Abriram = -1 },
		"link javascript":   func(f *Ficha) { f.Link = "javascript:alert(1)" },
		"link relativo":     func(f *Ficha) { f.Link = "/cs/pos-venda/1" },
		"campanha sem id":   func(f *Ficha) { f.Campanhas = []FichaCampanha{{Nome: "x"}} },
	}
	for nome, muda := range casos {
		f := ok
		muda(&f)
		require.ErrorIs(t, f.Validar(), ErrFichaInvalida, nome)
	}
	// Período nulo é válido (sem data nenhuma).
	f := ok
	f.Periodo = nil
	require.NoError(t, f.Validar())
}

// ── §6 a lista com UNION ALL ────────────────────────────────────────────────

func gravaEspelho(t *testing.T, ctx context.Context, repo *Repo, clienteDaqui uuid.UUID, id, titulo, enviado string, meios ...string) {
	t.Helper()
	f := fichaDoHub(clienteDaqui, id, enviado)
	f.Titulo, f.EnviadoEm, f.CriadoEm = titulo, enviado, enviado
	f.Meios = meios
	_, err := repo.GravarEspelho(ctx, OrigemHub, f, clienteDaqui)
	require.NoError(t, err)
}

func TestLista_UneProprioEEspelho_FiltrosContagensEItem(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM post_sale_mirrors WHERE client_id = $1`, seed.ClientID) })

	// 1 próprio enviado (junho/2026) + 1 próprio rascunho + 2 espelhos (nov/2026).
	proprio, _ := enviadoComUmDestinatario(t, ctx, repo, seed, "lista@empresa.com")
	rascunho, err := repo.CreateDraft(ctx, CreateDraftInput{ClientID: seed.ClientID, Title: "Rascunho próprio"})
	require.NoError(t, err)
	gravaEspelho(t, ctx, repo, seed.ClientID, "hub-a", "Espelho A (rádio)", "2030-01-01T10:00:00.000Z", "radio")
	gravaEspelho(t, ctx, repo, seed.ClientID, "hub-b", "Espelho B (rádio + OOH)", "2030-01-02T10:00:00.000Z", "radio", "ooh")

	f := ListFilter{ClientID: &seed.ClientID, PerPage: 100}
	page, err := repo.List(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 4, page.Total)
	require.Equal(t, ListCounts{All: 4, Sent: 3, Draft: 1}, page.Counts, "as contagens SOMAM os espelhos em Enviados")
	require.Len(t, page.Items, 4)

	// Ordem: sent_at/created_at decrescente — B, A (2030) e depois o próprio.
	require.Equal(t, "Espelho B (rádio + OOH)", page.Items[0].Title)
	require.Equal(t, "Espelho A (rádio)", page.Items[1].Title)

	// O item do espelho: origem, link, meios, cliente, "abriram X de Y".
	b := page.Items[0]
	require.Equal(t, "hub", b.Origin)
	require.NotNil(t, b.Link)
	require.Equal(t, "https://clientes.emidiastec.com.br/cs/pos-venda/hub-b", *b.Link)
	require.Equal(t, []string{"radio", "ooh"}, b.Media)
	require.Equal(t, "sent", b.Status)
	require.Equal(t, seed.ClientID, b.ClientID)
	require.NotEmpty(t, b.ClientName)
	require.Equal(t, 6, b.Recipients)
	require.Equal(t, 2, b.Opened)
	require.Equal(t, 1, b.Campaigns)
	require.Equal(t, "2026-11-23", b.PeriodFrom.Format("2006-01-02"))
	require.NotNil(t, b.SentAt)

	// O item próprio: origem emonitor, sem link.
	var achouProprio, achouRascunho bool
	for _, it := range page.Items {
		switch it.ID {
		case proprio.ID:
			achouProprio = true
			require.Equal(t, "emonitor", it.Origin)
			require.Nil(t, it.Link)
			require.Equal(t, []string{"radio"}, it.Media)
		case rascunho.ID:
			achouRascunho = true
			require.Equal(t, "emonitor", it.Origin)
		}
	}
	require.True(t, achouProprio && achouRascunho)

	// Estado: espelho é sempre enviado — entra em "enviado", sai de "rascunho".
	f.Status = "sent"
	sent, err := repo.List(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 3, sent.Total)
	f.Status = "draft"
	draft, err := repo.List(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 1, draft.Total)
	require.Equal(t, rascunho.ID, draft.Items[0].ID)
	require.Equal(t, ListCounts{All: 4, Sent: 3, Draft: 1}, draft.Counts, "contagens ignoram o próprio filtro de estado")
	f.Status = ""

	// Busca: título.
	f.Q = "Espelho A"
	q, err := repo.List(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 1, q.Total)
	require.Equal(t, "hub", q.Items[0].Origin)
	// Busca: nome do cliente (casa os 4).
	var nomeCliente string
	require.NoError(t, pool.QueryRow(ctx, `SELECT name FROM clients WHERE id = $1`, seed.ClientID).Scan(&nomeCliente))
	f.Q = nomeCliente
	q, err = repo.List(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 4, q.Total)
	f.Q = ""

	// Competência: novembro/2026 acha só os espelhos; junho/2026 acha só o próprio.
	f.Month = "2026-11"
	nov, err := repo.List(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 2, nov.Counts.All)
	f.Month = "2026-06"
	jun, err := repo.List(ctx, f)
	require.NoError(t, err)
	require.Equal(t, 1, jun.Counts.All, "só o próprio enviado de junho (rascunho sem bloco não tem período)")
	f.Month = "2026-09"
	set, err := repo.List(ctx, f)
	require.NoError(t, err)
	require.Zero(t, set.Total)
	f.Month = ""

	// Cliente: outro cliente não vê nenhum.
	outro := uuid.New()
	vazio, err := repo.List(ctx, ListFilter{ClientID: &outro})
	require.NoError(t, err)
	require.Zero(t, vazio.Total)
}

// Paginação MISTRADA no servidor: páginas de 3 percorrem a união sem repetir
// nem perder linha, e o total não muda com a página.
func TestLista_PaginacaoMisturadaNoServidor(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM post_sale_mirrors WHERE client_id = $1`, seed.ClientID) })

	enviadoComUmDestinatario(t, ctx, repo, seed, "pag1@empresa.com")
	enviadoComUmDestinatario(t, ctx, repo, seed, "pag2@empresa.com")
	for i, d := range []string{"01", "02", "03", "04", "05"} {
		gravaEspelho(t, ctx, repo, seed.ClientID, "hub-pag-"+d, "Espelho "+d, "2031-02-"+d+"T10:00:00.000Z", "radio")
		_ = i
	}

	vistos := map[uuid.UUID]bool{}
	for p := 1; p <= 3; p++ {
		page, err := repo.List(ctx, ListFilter{ClientID: &seed.ClientID, Page: p, PerPage: 3})
		require.NoError(t, err)
		require.Equal(t, 7, page.Total)
		for _, it := range page.Items {
			require.False(t, vistos[it.ID], "linha repetida entre páginas")
			vistos[it.ID] = true
		}
		if p < 3 {
			require.Len(t, page.Items, 3)
		} else {
			require.Len(t, page.Items, 1)
		}
	}
	require.Len(t, vistos, 7)
	fim, err := repo.List(ctx, ListFilter{ClientID: &seed.ClientID, Page: 4, PerPage: 3})
	require.NoError(t, err)
	require.Empty(t, fim.Items)
	require.Equal(t, 7, fim.Total)
}

// D4: o espelho não entra em NENHUMA consulta de envio/pendência/destinatário.
// Ele não tem linha em post_sale_reports — a tabela separada é a garantia; este
// teste a trava contra uma "otimização" que junte as duas.
func TestEspelho_NaoEhRelatorioProprio(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM post_sale_mirrors WHERE client_id = $1`, seed.ClientID) })
	gravaEspelho(t, ctx, repo, seed.ClientID, "hub-d4", "Espelho D4", "2030-03-01T10:00:00.000Z", "radio")

	var n int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM post_sale_reports WHERE client_id = $1`, seed.ClientID).Scan(&n))
	require.Zero(t, n)
	require.NoError(t, pool.QueryRow(ctx, `
		SELECT count(*) FROM post_sale_report_recipients rc
		  JOIN post_sale_reports r ON r.id = rc.report_id WHERE r.client_id = $1`, seed.ClientID).Scan(&n))
	require.Zero(t, n)

	// E a lista o mostra mesmo assim — sem destinatário próprio ("de 6" vem da ficha).
	var id uuid.UUID
	require.NoError(t, pool.QueryRow(ctx, `SELECT id FROM post_sale_mirrors WHERE origin_id = 'hub-d4'`).Scan(&id))
	_, err := repo.Get(ctx, id)
	require.ErrorIs(t, err, ErrNotFound, "Get/Recipients/Resend/Revoke só enxergam relatório próprio")
	require.ErrorIs(t, repo.RevokeRecipient(ctx, id, seed.AdminID), ErrNotFound)
}

// ── §4.3 as fichas para a conferência do hub ────────────────────────────────

func TestFichasEnviadas_SoProprioEnviado_PaginaPorCursor(t *testing.T) {
	ctx, pool := newTestDB(t)
	seed := seedScenario(t, ctx, pool)
	repo := NewRepo(pool)
	repo.SetHub(nil, "https://e-monitor.online")
	t.Cleanup(func() { pool.Exec(ctx, `DELETE FROM post_sale_mirrors WHERE client_id = $1`, seed.ClientID) })

	a, _ := enviadoComUmDestinatario(t, ctx, repo, seed, "f1@empresa.com")
	b, _ := enviadoComUmDestinatario(t, ctx, repo, seed, "f2@empresa.com")
	c, _ := enviadoComUmDestinatario(t, ctx, repo, seed, "f3@empresa.com")
	rascunho, err := repo.CreateDraft(ctx, CreateDraftInput{ClientID: seed.ClientID, Title: "rascunho"})
	require.NoError(t, err)
	gravaEspelho(t, ctx, repo, seed.ClientID, "hub-nao-volta", "Espelho que nunca volta", "2030-01-01T10:00:00.000Z", "radio")

	meus := map[string]bool{a.ID.String(): true, b.ID.String(): true, c.ID.String(): true}
	achados := map[string]bool{}
	cursor := ""
	paginas := 0
	for {
		fs, prox, err := repo.FichasEnviadas(ctx, 2, cursor)
		require.NoError(t, err)
		paginas++
		for _, f := range fs {
			require.NotEqual(t, rascunho.ID.String(), f.ID, "rascunho nunca atravessa")
			require.NotEqual(t, "hub-nao-volta", f.ID, "espelho do hub nunca volta ao hub")
			if meus[f.ID] {
				require.False(t, achados[f.ID], "repetida entre páginas")
				achados[f.ID] = true
				require.NoError(t, f.Validar())
			}
		}
		if prox == nil {
			break
		}
		cursor = *prox
		require.Less(t, paginas, 1000)
	}
	require.Equal(t, meus, achados, "as três enviadas apareceram, em páginas de 2")

	_, _, err = repo.FichasEnviadas(ctx, 10, "nao-e-uuid")
	require.ErrorIs(t, err, ErrCursorInvalido)
}

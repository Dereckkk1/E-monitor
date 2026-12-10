package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"radiocheck/internal/acoes"
	"radiocheck/internal/users"
)

// ── user.upsert ─────────────────────────────────────────────────────────────

type dadosUsuario struct {
	HubUserID string  `json:"hubUserId"`
	Email     string  `json:"email"`
	Name      *string `json:"name"`
	Phone     *string `json:"phone"`
	Active    *bool   `json:"active"`
	// Level é "client" ou "internal". Só "client" cria conta aqui.
	Level string `json:"level"`
	// Clients é a carteira do hub (hubClientId de cada empresa).
	Clients []struct {
		HubClientID string `json:"hubClientId"`
	} `json:"clients"`
	// AtualizadoEm é o `updatedAt` do usuário no hub (ISO 8601). É o relógio da
	// regra da última alteração; ausente = hub antigo, sem regra.
	AtualizadoEm *string `json:"atualizadoEm"`
}

const (
	acaoCriado     = "criado"
	acaoAtualizado = "atualizado"
	acaoIgnorado   = "ignorado"
)

// respondeUsuario escreve a resposta do `user.upsert`, no estilo das outras
// (`ok` + `externalId`) com `acao`, `motivo` e a contagem de carteira ignorada.
func (h *HubSyncHandler) respondeUsuario(w http.ResponseWriter, id *string, acao, motivo string, ignorados int) {
	res := syncResposta{OK: true, ExternalID: id, Acao: acao, Motivo: motivo}
	if ignorados > 0 {
		res.ClientesIgnorados = &ignorados
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

// servicoDeUsuario monta as ações de usuário que o receptor usa — as MESMAS da
// tela /admin/users e do MCP (CriarUsuario, EditarUsuario), para a validação, a
// carteira e o escopo viverem num lugar só.
//
// BoasVindas fica nil DE PROPÓSITO: o receptor nunca emite convite, e sem
// emissor a ação não consegue mandar e-mail nem que alguém peça (e a entrada
// vai com EnviarBoasVindas=false de qualquer jeito). O Hub entra para que a
// proteção de anti-eco seja a do contexto (acoes.ComSemEco) e não o acaso de o
// hub estar desligado.
func (h *HubSyncHandler) servicoDeUsuario() *acoes.Servico {
	s := &acoes.Servico{Usuarios: users.NewRepo(h.db)}
	if h.hub != nil {
		s.Hub = h.hub
	}
	return s
}

// upsertUsuario espelha aqui o usuário que o hub acabou de criar ou editar —
// spec do hub 2026-12-10-sync-usuarios-hub-emonitor, "Hub → E-monitor".
//
// # O que mudou (a decisão D9 reaberta)
//
// Até a fatia 2 o receptor só atualizava nome, telefone e ativo de quem JÁ
// existia, e a carteira era do E-monitor (D9). Em 2026-12-10 o Dereck pediu os
// dois lados sincronizados: o hub agora CRIA o usuário `client` aqui e leva a
// carteira. O papel (`viewer`) continua sendo daqui — o hub nunca promove ninguém.
//
// # Os cinco passos
//
//  1. Casa por hub_id; senão por e-mail (sem diferenciar caixa, com trim) numa
//     conta SEM hub_id, e grava o hub_id.
//  2. Sem casamento e level=="client": CRIA, em silêncio — viewer, senha
//     aleatória que ninguém conhece, nenhum e-mail. Interno não nasce aqui (nasce
//     no SSO).
//  3. Carteira: hubClientId → clients.hub_id. O que não traduz é ignorado e
//     contado. O conjunto fica IGUAL ao traduzido, só para viewer.
//  4. Conflito: se o users.updated_at daqui é MAIS NOVO que o atualizadoEm,
//     nome, telefone, carteira e reativação não valem. `active:false` vale sempre.
//  5. Anti-eco: tudo corre com acoes.ComSemEco — nada volta ao hub.
func (h *HubSyncHandler) upsertUsuario(w http.ResponseWriter, r *http.Request, env syncEnvelope) {
	var d dadosUsuario
	if err := json.Unmarshal(env.Data, &d); err != nil || d.HubUserID == "" {
		http.Error(w, "missing_hub_user_id", http.StatusBadRequest)
		return
	}
	// ComSemEco é o passo 5, e vale para TUDO daqui para baixo.
	ctx := acoes.ComSemEco(r.Context())
	ativo := d.Active == nil || *d.Active
	email := strings.ToLower(strings.TrimSpace(d.Email))
	atualizadoEm := parseISO(d.AtualizadoEm)
	repo := users.NewRepo(h.db)
	svc := h.servicoDeUsuario()

	// ── 1) Casamento ────────────────────────────────────────────────────────
	u, err := repo.GetByHubID(ctx, d.HubUserID)
	porEmail := false
	if errors.Is(err, pgx.ErrNoRows) && email != "" {
		// O degrau do e-mail exige hub_id NULO: sem isso um evento reapontaria
		// para outra pessoa a identidade de uma conta já vinculada.
		var id uuid.UUID
		qerr := h.db.QueryRow(ctx, `
			SELECT id FROM users
			 WHERE LOWER(BTRIM(email)) = $1 AND hub_id IS NULL AND deleted_at IS NULL
			 LIMIT 1`, email).Scan(&id)
		switch {
		case qerr == nil:
			u, err = repo.Get(ctx, id)
			porEmail = true
		case errors.Is(qerr, pgx.ErrNoRows):
			// segue sem casamento
		default:
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	semCasamento := errors.Is(err, pgx.ErrNoRows)

	// ── 3) Carteira traduzida (serve a criação e a atualização) ─────────────
	traduzida, ignorados, err := h.traduzirCarteira(ctx, d)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// ── 2) Sem casamento ────────────────────────────────────────────────────
	if semCasamento {
		h.criarUsuarioDoHub(ctx, w, svc, d, email, ativo, atualizadoEm, traduzida, ignorados)
		return
	}

	// ── Casou ───────────────────────────────────────────────────────────────
	mudou := false

	if porEmail {
		if err := repo.SetHubID(ctx, u.ID, d.HubUserID); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		mudou = true
	}

	// ── 4) Regra da última alteração ────────────────────────────────────────
	// Comparação em milissegundo: o atualizadoEm do hub tem ms, o updated_at
	// daqui tem µs, e 12:00:00.500123 não é "mais novo" que 12:00:00.500.
	localMaisNovo := atualizadoEm != nil && u.UpdatedAt.Truncate(time.Millisecond).After(*atualizadoEm)

	var ed acoes.EdicaoUsuario
	temEdicao := false
	if !ativo {
		// Desativar vence SEMPRE, mesmo com o local mais novo.
		if u.IsActive {
			f := false
			ed.Ativo = &f
			temEdicao = true
		}
	}
	if !localMaisNovo {
		if ativo && !u.IsActive {
			t := true
			ed.Ativo = &t
			temEdicao = true
		}
		if d.Name != nil && strings.TrimSpace(*d.Name) != "" && *d.Name != u.Name {
			ed.Nome = d.Name
			temEdicao = true
		}
		if d.Phone != nil && (u.Phone == nil || *d.Phone != *u.Phone) {
			ed.Telefone = d.Phone
			temEdicao = true
		}
		// Carteira: só viewer (admin e operator nunca têm), só quando o hub fala
		// de um cliente, e só quando algo traduziu — carteira vazia não é
		// representável num viewer (o CHECK exige um principal).
		if u.Role == "viewer" && d.Level != "internal" && len(traduzida) > 0 && !mesmoConjunto(u.ClientIDs, traduzida) {
			ed.ClienteIDs = &traduzida
			temEdicao = true
		}
	}

	if temEdicao {
		if _, err := svc.EditarUsuario(ctx, u.ID, ed); err != nil {
			var rec *acoes.Recusa
			if errors.As(err, &rec) {
				// Recusa = nada gravado e não adianta repetir (o 500 faria o hub
				// tentar oito vezes o que vai falhar oito vezes).
				zap.L().Warn("hub: user.upsert recusado pela ação de usuário",
					zap.String("user_id", u.ID.String()), zap.String("codigo", rec.Codigo))
				id := u.ID.String()
				h.respondeUsuario(w, &id, acaoIgnorado, rec.Codigo, ignorados)
				return
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		mudou = true
	}

	// O Update e o SetClients carimbam NOW(); a conta que espelha o hub carrega
	// o relógio do hub (ou o dela, se era mais nova). Sem isto, o evento
	// seguinte, de um instante ENTRE os dois, cairia na regra do "local mais novo".
	if mudou && atualizadoEm != nil {
		final := *atualizadoEm
		if u.UpdatedAt.After(final) {
			final = u.UpdatedAt
		}
		if err := repo.SetUpdatedAt(ctx, u.ID, final); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}

	id := u.ID.String()
	switch {
	case mudou:
		h.respondeUsuario(w, &id, acaoAtualizado, "", ignorados)
	case localMaisNovo:
		h.respondeUsuario(w, &id, acaoIgnorado, "local-mais-novo", ignorados)
	default:
		h.respondeUsuario(w, &id, acaoIgnorado, "sem-mudanca", ignorados)
	}
}

// criarUsuarioDoHub é o passo 2: cria em silêncio a conta `client` que o hub
// mandou e ainda não existe aqui.
func (h *HubSyncHandler) criarUsuarioDoHub(ctx context.Context, w http.ResponseWriter, svc *acoes.Servico,
	d dadosUsuario, email string, ativo bool, atualizadoEm *time.Time, carteira []uuid.UUID, ignorados int) {

	// Interno não nasce aqui (nasce no SSO, como sempre), e evento sem level é de
	// hub antigo: o comportamento de antes, "a pessoa ainda não clicou".
	if d.Level != "client" {
		h.respondeUsuario(w, nil, acaoIgnorado, "sem-conta-local", ignorados)
		return
	}
	if email == "" {
		h.respondeUsuario(w, nil, acaoIgnorado, "sem-email", ignorados)
		return
	}
	// Um viewer EXIGE ao menos um cliente (CHECK users_client_role_consistency).
	if len(carteira) == 0 {
		h.respondeUsuario(w, nil, acaoIgnorado, "carteira-vazia", ignorados)
		return
	}

	// Senha que ninguém conhece: a conta existe, o login local dela só passa a
	// funcionar depois de um reset. É o mesmo desenho do JIT do SSO.
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	nome := ""
	if d.Name != nil {
		nome = strings.TrimSpace(*d.Name)
	}
	if nome == "" {
		// O nome é obrigatório aqui; sem ele, a parte antes do @ (a CS corrige
		// depois). Melhor que recusar o evento inteiro.
		nome = strings.SplitN(email, "@", 2)[0]
	}
	hubID := d.HubUserID
	semAlerta := false
	u, _, err := svc.CriarUsuario(ctx, acoes.EntradaUsuario{
		Email:      email,
		Senha:      hex.EncodeToString(buf),
		Nome:       nome,
		Telefone:   d.Phone,
		Papel:      "client",
		ClienteIDs: carteira,
		HubID:      &hubID,
		// NENHUM e-mail: nem boas-vindas (EnviarBoasVindas=false), nem alerta.
		EnviarBoasVindas: false,
		RecebeAlertas:    &semAlerta,
	})
	if err != nil {
		var rec *acoes.Recusa
		if errors.As(err, &rec) {
			// Quase sempre email_taken: o e-mail é de uma conta já vinculada a OUTRO
			// hub_id. Não rouba (ver o degrau do e-mail) e não adianta repetir.
			zap.L().Warn("hub: user.upsert não criou o usuário",
				zap.String("hub_user_id", d.HubUserID), zap.String("codigo", rec.Codigo))
			h.respondeUsuario(w, nil, acaoIgnorado, rec.Codigo, ignorados)
			return
		}
		// Inclui ErroAposEscrita (criou com a carteira parcial): o 500 faz o hub
		// repetir, e a repetição casa por hub_id e acerta a carteira.
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	repo := users.NewRepo(h.db)
	if !ativo {
		f := false
		if _, err := svc.EditarUsuario(ctx, u.ID, acoes.EdicaoUsuario{Ativo: &f}); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	if atualizadoEm != nil {
		if err := repo.SetUpdatedAt(ctx, u.ID, *atualizadoEm); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
	}
	id := u.ID.String()
	h.respondeUsuario(w, &id, acaoCriado, "", ignorados)
}

// traduzirCarteira converte os hubClientId do evento em ids do E-monitor
// (clients.hub_id). Devolve também quantos NÃO traduziram: esses são ignorados e
// vão ao log (só os ids do hub — nunca o e-mail da pessoa), nunca viram cliente.
func (h *HubSyncHandler) traduzirCarteira(ctx context.Context, d dadosUsuario) ([]uuid.UUID, int, error) {
	vistos := map[string]bool{}
	hubIDs := make([]string, 0, len(d.Clients))
	for _, c := range d.Clients {
		if c.HubClientID == "" || vistos[c.HubClientID] {
			continue
		}
		vistos[c.HubClientID] = true
		hubIDs = append(hubIDs, c.HubClientID)
	}
	if len(hubIDs) == 0 {
		return nil, 0, nil
	}
	rows, err := h.db.Query(ctx, `SELECT id, hub_id FROM clients WHERE hub_id = ANY($1)`, hubIDs)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	achados := map[string]uuid.UUID{}
	for rows.Next() {
		var id uuid.UUID
		var hubID string
		if err := rows.Scan(&id, &hubID); err != nil {
			return nil, 0, err
		}
		achados[hubID] = id
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	// Na ordem do evento: o principal (primeiro) é estável entre repetições.
	out := make([]uuid.UUID, 0, len(achados))
	var perdidos []string
	for _, hid := range hubIDs {
		if id, ok := achados[hid]; ok {
			out = append(out, id)
		} else {
			perdidos = append(perdidos, hid)
		}
	}
	if len(perdidos) > 0 {
		zap.L().Warn("hub: user.upsert com clientes que não existem aqui; ignorados",
			zap.String("hub_user_id", d.HubUserID), zap.Strings("hub_client_ids", perdidos))
	}
	return out, len(perdidos), nil
}

// mesmoConjunto diz se as duas listas têm os mesmos ids, sem olhar a ordem.
func mesmoConjunto(a, b []uuid.UUID) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[uuid.UUID]struct{}, len(a))
	for _, x := range a {
		set[x] = struct{}{}
	}
	for _, x := range b {
		if _, ok := set[x]; !ok {
			return false
		}
	}
	return true
}

// parseISO lê o atualizadoEm; vazio ou ilegível = nil (sem regra de conflito,
// como num hub antigo). O truncamento a ms casa com o `toISOString()` do hub.
func parseISO(s *string) *time.Time {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(*s))
	if err != nil {
		return nil
	}
	t = t.UTC().Truncate(time.Millisecond)
	return &t
}

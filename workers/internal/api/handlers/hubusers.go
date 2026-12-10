package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"radiocheck/internal/acoes"
)

// ListUsers atende `GET /v1/internal/hub/users` — a listagem que o hub pagina
// na reconciliação noturna do RFC-001 §9.6.
//
// # Por que existe, se o sync já empurra tudo
//
// Porque empurrar é uma promessa sobre o FUTURO, e a reconciliação é uma
// pergunta sobre o PRESENTE. Um evento que morreu na DLQ há duas semanas, um
// `UPDATE` feito à mão no banco daqui, uma conta desativada localmente pelo
// admin do E-monitor: nada disso passa pelo outbox, e o hub não teria como
// saber. Esta rota é o que permite comparar em vez de confiar.
//
// Mesma autenticação do `POST /hub/sync` — a chave de plataforma. É leitura de
// dado pessoal (nome, e-mail, situação) e por isso não fica atrás de nada mais
// fraco que a porta que já existe.
//
// # O escopo
//
// Devolve o que a reconciliação compara: identidade, vínculo, papel, carteira e
// o relógio (`updated_at`) da regra da última alteração.
//
// ⚠️ A decisão D9 ("o hub nunca vê a carteira do E-monitor") foi REABERTA em
// 2026-12-10, spec do hub 2026-12-10-sync-usuarios-hub-emonitor: os dois lados
// passaram a sincronizar usuários e carteira, e a reconciliação diária do hub
// precisa da carteira daqui para criar/ligar o que o evento perdeu. Entram
// `role`, `client_ids` (ids do E-MONITOR, na ordem canônica da carteira),
// `updated_at` (ISO, ms, UTC) e `hub_id`. O que já existia (`externalId`,
// `hubUserId`, ...) continua, para o hub antigo não quebrar. Continua sem senha,
// sem token e sem permissão além do papel — uma listagem generosa viraria, com o
// tempo, uma API de exportação de base que ninguém decidiu criar.
func (h *HubSyncHandler) ListUsers(w http.ResponseWriter, r *http.Request) {
	if h.hub == nil || !h.hub.ChaveConfere(r.Header.Get("X-Hub-Platform-Key")) {
		http.Error(w, "invalid_platform_key", http.StatusUnauthorized)
		return
	}

	// Cursor por `id`, não por `created_at`: duas contas criadas no mesmo
	// instante fariam a paginação por data pular ou repetir linha — e numa
	// reconciliação, pular linha é exatamente o defeito que ela existe para
	// achar.
	cursor := r.URL.Query().Get("cursor")
	limite := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limite = n
		}
	}

	sql := `SELECT id, email, name, is_active, hub_id, role, updated_at,
	               COALESCE((SELECT array_agg(uc.client_id::text ORDER BY uc.created_at, uc.client_id)
	                         FROM user_clients uc WHERE uc.user_id = users.id), '{}')
	          FROM users
	         WHERE deleted_at IS NULL`
	args := []any{}
	if cursor != "" {
		sql += ` AND id > $1`
		args = append(args, cursor)
	}
	sql += ` ORDER BY id LIMIT ` + strconv.Itoa(limite+1)

	rows, err := h.db.Query(r.Context(), sql, args...)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	type linha struct {
		ExternalID string  `json:"externalId"`
		Email      string  `json:"email"`
		Name       string  `json:"name"`
		Active     bool    `json:"active"`
		HubUserID  *string `json:"hubUserId"`
		Role       string  `json:"role"`
		// Os quatro do contrato de 2026-12-10 (snake_case, como a spec os nomeia).
		// `hub_id` repete `hubUserId`: o antigo fica para quem já o lê.
		HubID     *string  `json:"hub_id"`
		ClientIDs []string `json:"client_ids"`
		UpdatedAt string   `json:"updated_at"`
	}
	out := make([]linha, 0, limite)
	for rows.Next() {
		var l linha
		var atualizado time.Time
		if err := rows.Scan(&l.ExternalID, &l.Email, &l.Name, &l.Active, &l.HubUserID, &l.Role,
			&atualizado, &l.ClientIDs); err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		l.HubID = l.HubUserID
		l.UpdatedAt = atualizado.UTC().Format(acoes.FormatoISO)
		out = append(out, l)
	}
	if rows.Err() != nil {
		// Erro no meio da varredura devolve página TRUNCADA se ignorado — e uma
		// página truncada faz a reconciliação concluir que as contas que faltam
		// sumiram da plataforma, marcando gente em erro por engano.
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Pediu-se um a mais só para saber se há próxima página, sem COUNT.
	var proximo *string
	if len(out) > limite {
		out = out[:limite]
		p := out[len(out)-1].ExternalID
		proximo = &p
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"users":      out,
		"nextCursor": proximo,
	})
}

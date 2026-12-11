package handlers

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.uber.org/zap"

	"radiocheck/internal/postsale"
)

// Espelho de pós-venda, lado RECEPTOR — spec do hub
// 2026-12-10-espelho-pos-venda-hub-emonitor.md, §4.2 (receber `post_sale.upsert`)
// e §4.3 (o `GET /hub/pos-vendas` que a conferência diária do hub pagina).
//
// ⚠️ D4 — nada de e-mail, nunca. Nada neste arquivo toca o mailer, o serviço de
// pós-venda (Publish/Resend) nem a tabela de destinatários: o receptor só chama
// `GravarEspelho`, que escreve em `post_sale_mirrors`. E NUNCA emite ao hub (o
// espelho vindo do hub não volta ao hub — o `h.hub` aqui só confere a chave).

// ComPosVenda liga o receptor e o endpoint ao repositório de pós-venda que o
// processo já usa — o MESMO que emite, para o `link` das fichas ter a base
// pública configurada em `SetHub`. Sem isto cai num repositório próprio sobre o
// mesmo pool (o que basta ao receptor, que não monta link).
func (h *HubSyncHandler) ComPosVenda(r *postsale.Repo) *HubSyncHandler {
	h.posVenda = r
	return h
}

func (h *HubSyncHandler) repoPosVenda() *postsale.Repo {
	if h.posVenda != nil {
		return h.posVenda
	}
	return postsale.NewRepo(h.db)
}

// dadosPosVenda é o `data` do `post_sale.upsert`: o hub manda a ficha do §3 dentro
// de `postSale`, ao lado do `eventId`/`emitidoEm` do envelope do outbox.
type dadosPosVenda struct {
	PostSale *postsale.Ficha `json:"postSale"`
}

// upsertPosVenda espelha a ficha de um pós-venda enviado no hub.
//
//  1. Ficha malformada (ou sem `postSale`) → 400: é defeito de quem mandou, e
//     retentar não cura.
//  2. O cliente se traduz por `clients.hub_id`. Sem cliente aqui → 200 com
//     `ignorado` (o outbox tentaria oito vezes por uma ausência que é estado
//     NORMAL: nem todo cliente do hub existe no E-monitor) e vai ao log.
//  3. Só grava se a ficha é MAIS NOVA que a guardada. Mais velha ou igual → 200
//     `ignorado`/`mais-velho`, idempotente.
func (h *HubSyncHandler) upsertPosVenda(w http.ResponseWriter, r *http.Request, env syncEnvelope) {
	var d dadosPosVenda
	if err := json.Unmarshal(env.Data, &d); err != nil || d.PostSale == nil {
		http.Error(w, "missing_post_sale", http.StatusBadRequest)
		return
	}
	if err := d.PostSale.Validar(); err != nil {
		http.Error(w, "invalid_post_sale", http.StatusBadRequest)
		return
	}
	ficha := *d.PostSale

	var clienteID uuid.UUID
	err := h.db.QueryRow(r.Context(), `SELECT id FROM clients WHERE hub_id = $1`, ficha.ClienteID).Scan(&clienteID)
	if errors.Is(err, pgx.ErrNoRows) {
		// Só ids no log: a ficha não tem dado pessoal, e o título é do cliente.
		zap.L().Warn("hub: post_sale.upsert de cliente que não existe aqui; ignorado",
			zap.String("hub_client_id", ficha.ClienteID), zap.String("hub_post_sale_id", ficha.ID))
		h.respondeUsuario(w, nil, acaoIgnorado, "cliente-sem-ponte", 0)
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	gravou, err := h.repoPosVenda().GravarEspelho(r.Context(), postsale.OrigemHub, ficha, clienteID)
	if err != nil {
		if errors.Is(err, postsale.ErrFichaInvalida) {
			http.Error(w, "invalid_post_sale", http.StatusBadRequest)
			return
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if !gravou {
		h.respondeUsuario(w, nil, acaoIgnorado, "mais-velho", 0)
		return
	}
	h.respondeUsuario(w, nil, "espelhado", "", 0)
}

// ListPosVendas atende `GET /v1/internal/hub/pos-vendas` — a leitura que a
// conferência diária do hub pagina (§4.3). Mesma porta e MESMA chave do
// `/hub/users`: servidor a servidor, sem sessão.
//
// Devolve só os pós-vendas PRÓPRIOS já ENVIADOS, no formato da ficha do §3 —
// rascunho nunca atravessa (D2), e o espelho vindo do hub nunca volta (está
// noutra tabela). `{ items: [ficha], nextCursor }`, cursor por id.
//
// ⚠️ Erro no meio da varredura é 500, nunca página truncada: o hub PODA os
// espelhos que não vieram, e uma página curta o faria apagar o que existe.
func (h *HubSyncHandler) ListPosVendas(w http.ResponseWriter, r *http.Request) {
	if h.hub == nil || !h.hub.ChaveConfere(r.Header.Get("X-Hub-Platform-Key")) {
		http.Error(w, "invalid_platform_key", http.StatusUnauthorized)
		return
	}
	limite := 200
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n <= 500 {
			limite = n
		}
	}
	itens, proximo, err := h.repoPosVenda().FichasEnviadas(r.Context(), limite, r.URL.Query().Get("cursor"))
	if errors.Is(err, postsale.ErrCursorInvalido) {
		http.Error(w, "invalid_cursor", http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"items":      itens,
		"nextCursor": proximo,
	})
}

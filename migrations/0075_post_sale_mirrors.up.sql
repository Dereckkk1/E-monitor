-- 0075_post_sale_mirrors.up.sql
-- Espelho de pós-venda: o pós-venda ENVIADO no hub aparece na lista da equipe
-- do E-monitor (/admin/pos-venda), só para consulta. Spec do hub
-- 2026-12-10-espelho-pos-venda-hub-emonitor.md, §6.
--
-- Esta tabela é SEPARADA de post_sale_reports de propósito: a ficha espelhada
-- não tem destinatário, token, payload nem status. Colocá-la na tabela dos
-- relatórios próprios faria cada consulta de envio, reenvio, revogação e
-- pendência precisar lembrar de excluí-la — e o primeiro que esquecesse mandaria
-- e-mail em nome de um documento que não é daqui (D4: nada de e-mail, nunca).
--
-- Migration puramente estrutural (CREATE TABLE de tabela nova): não lê dado
-- existente nem adiciona constraint sobre ele — fora do risco da regra 4.8 do
-- CLAUDE.md. Tabela nasce vazia; o hub a enche pelo post_sale.upsert.
BEGIN;

CREATE TABLE post_sale_mirrors (
    id                UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    -- Quem é a origem da ficha. Hoje só o hub; o CHECK existe para uma terceira
    -- origem ter de passar por uma migration, e não por um INSERT descuidado.
    origin            TEXT NOT NULL CHECK (origin IN ('hub')),
    -- Id do pós-venda NA ORIGEM (id do hub). Texto: o hub usa ObjectId.
    origin_id         TEXT NOT NULL,
    -- CASCADE: cliente apagado ou fundido leva o espelho junto. Não é documento
    -- daqui — a origem continua com o dela e reenvia no próximo evento.
    client_id         UUID NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
    title             TEXT NOT NULL,
    -- Meios da ficha: 'radio' e/ou 'ooh'. Com 'ooh' a lista mostra "rádio + OOH".
    media             TEXT[] NOT NULL DEFAULT '{}',
    -- [{id, nome, codigo}] — campanhas NA ORIGEM, só para exibição e busca.
    campaigns         JSONB NOT NULL DEFAULT '[]',
    period_from       DATE,
    period_to         DATE,
    origin_created_at TIMESTAMPTZ NOT NULL,
    sent_at           TIMESTAMPTZ NOT NULL,
    -- "abriram X de Y" = opened de recipients, a MESMA conta da lista da origem.
    recipients        INTEGER NOT NULL DEFAULT 0,
    opened            INTEGER NOT NULL DEFAULT 0,
    -- Tela do pós-venda na origem: é para onde a linha leva.
    link              TEXT NOT NULL,
    -- Relógio da regra "guarda só se for mais novo".
    origin_updated_at TIMESTAMPTZ NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT post_sale_mirrors_origin_uniq UNIQUE (origin, origin_id),
    CONSTRAINT post_sale_mirrors_period_order CHECK (
        period_from IS NULL OR period_to IS NULL OR period_from <= period_to)
);

CREATE INDEX post_sale_mirrors_client_idx
    ON post_sale_mirrors (client_id, sent_at DESC);

CREATE TRIGGER trg_post_sale_mirrors_touch BEFORE UPDATE ON post_sale_mirrors
    FOR EACH ROW EXECUTE FUNCTION touch_updated_at();

COMMIT;

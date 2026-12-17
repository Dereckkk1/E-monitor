-- 0079_station_billing_contacts.up.sql
-- Contatos de cobrança da emissora (Sugestão #43 do hub). Spec do hub
-- docs/superpowers/specs/2026-12-16-cobranca-emissoras-design.md §5.1.
--
-- Toda segunda o hub manda à emissora a cobrança das falhas da semana anterior:
-- Para = emails_to, Cc = emails_cc (+ os internos, que moram no hub). Vazio no
-- Para = a emissora não recebe e aparece para a CS. O e-mail comercial do
-- catálogo (stations.metadata.commercial_email, vindo do E-rádios) NÃO é usado.
--
-- Tabela separada de `stations` de propósito: nenhuma importação de catálogo
-- (E-rádios, Anatel) escreve aqui.
--
-- Migration puramente estrutural (CREATE TABLE nova, vazia): não lê nem toca
-- dado existente — fora do risco da regra 4.8 do CLAUDE.md.
--
-- SAFETY (convenção 0062/0068/0072/0078): a FK para `stations` pede um lock que
-- conflita com escrita em `stations` (o health check grava last_health_check o
-- tempo todo). Com o timeout, a migration falha rápido em vez de enfileirar.
-- RECUPERAÇÃO: ao estourar, a versão 79 fica `dirty`; rode
-- `UPDATE schema_migrations SET version=78, dirty=false` e faça o redeploy.

BEGIN;

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

CREATE TABLE IF NOT EXISTS station_billing_contacts (
    station_id UUID PRIMARY KEY REFERENCES stations(id) ON DELETE CASCADE,
    emails_to  TEXT[] NOT NULL DEFAULT '{}',
    emails_cc  TEXT[] NOT NULL DEFAULT '{}',
    -- Texto livre normalizado; ainda não usados (cobrança por WhatsApp em 2027).
    phones     TEXT[] NOT NULL DEFAULT '{}',
    -- planilha = carga inicial (cmd/importar-contatos-cobranca);
    -- tela = edição em /stations/:id/edit.
    source     TEXT NOT NULL CHECK (source IN ('planilha', 'tela')),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_by UUID REFERENCES users(id) ON DELETE SET NULL,
    -- NULL dentro do array passaria por qualquer validação de elemento.
    CONSTRAINT station_billing_contacts_sem_null CHECK (
        array_position(emails_to, NULL) IS NULL
        AND array_position(emails_cc, NULL) IS NULL
        AND array_position(phones, NULL) IS NULL)
);

COMMIT;

-- 0078_hub_failure_status.up.sql
-- Situação das falhas que o hub manda ao E-monitor (Sugestão #44). Spec do hub
-- docs/superpowers/specs/2026-12-16-cs-situacao-falhas-emonitor-design.md §4.1.
--
-- O hub é o dono da conta (F3): depois de cada busca e de cada marcação da CS ele
-- envia a FOTOGRAFIA inteira da campanha (evento failure_status.replace) e o
-- E-monitor troca a da campanha numa transação. A grade de /detections e a janela
-- do dia leem daqui o (i) e a frase.
--
-- Migration puramente estrutural (CREATE TABLE de duas tabelas novas, vazias): não lê nem
-- toca dado existente — fora do risco da regra 4.8 do CLAUDE.md.
--
-- SAFETY (convenção 0062/0068/0072): cada FK para `campaigns` pede um lock que
-- conflita com escrita em `campaigns`, e no deploy a API antiga continua escrevendo
-- ali. Com o timeout, a migration falha rápido em vez de enfileirar tráfego real.
-- RECUPERAÇÃO: ao estourar, a versão 78 fica `dirty`; rode
-- `UPDATE schema_migrations SET version=77, dirty=false` e faça o redeploy.

BEGIN;

SET LOCAL lock_timeout = '5s';
SET LOCAL statement_timeout = '60s';

CREATE TABLE IF NOT EXISTS hub_failure_status (
    -- CASCADE: a fotografia é cópia de consulta; o hub reenvia na próxima busca.
    campaign_id    UUID NOT NULL REFERENCES campaigns(id) ON DELETE CASCADE,
    -- Sem FK de propósito (§4.1): emissora ou tipo que não existe aqui só não
    -- casa com nenhuma célula da grade.
    station_id     UUID NOT NULL,
    type_id        UUID NOT NULL,
    -- O dia da falha (calendário de São Paulo, como a célula-dia da grade).
    day            DATE NOT NULL,
    situation      TEXT NOT NULL
                   CHECK (situation IN ('em_verificacao', 'bonificada', 'parcial', 'falhou', 'alinhado')),
    failures       INTEGER NOT NULL CHECK (failures >= 0),
    paid           INTEGER NOT NULL CHECK (paid >= 0),
    -- Uma data por falha paga (o dia da extra que a pagou), em ordem; repete
    -- quando extras do mesmo dia pagaram duas falhas.
    paid_on        DATE[] NOT NULL DEFAULT '{}',
    -- Só com situation = 'parcial': o que vale para o que não foi pago.
    remainder      TEXT CHECK (remainder IN ('falhou', 'alinhado', 'em_verificacao')),
    -- Quando o hub gerou a fotografia (o "atualizado em" da tela) e até que dia
    -- a conta do hub vai.
    snapshot_at    TIMESTAMPTZ NOT NULL,
    computed_until DATE,
    PRIMARY KEY (campaign_id, station_id, type_id, day),
    CONSTRAINT hub_failure_status_paid_le_failures CHECK (paid <= failures),
    CONSTRAINT hub_failure_status_paid_on_len CHECK (cardinality(paid_on) = paid),
    CONSTRAINT hub_failure_status_paid_on_after_day CHECK (day < ALL (paid_on)),
    -- `day < ALL (paid_on)` com um elemento NULL dá NULL, e CHECK com NULL passa:
    -- sem esta, {26/11, NULL} com paid = 2 gravaria.
    CONSTRAINT hub_failure_status_paid_on_no_null CHECK (array_position(paid_on, NULL) IS NULL),
    CONSTRAINT hub_failure_status_remainder_only_parcial CHECK (remainder IS NULL OR situation = 'parcial')
);

-- A marca d'água da fotografia, UMA por campanha: o snapshot_at da última que o
-- Replace aceitou. O guarda de "mais velho" lê daqui, não de max(snapshot_at) das
-- linhas: uma fotografia vazia apaga as linhas, e com elas o relógio — um reenvio
-- atrasado mais velho seria aceito e ressuscitaria falhas já resolvidas. Gravada
-- na mesma transação e sob o mesmo advisory lock da troca.
CREATE TABLE IF NOT EXISTS hub_failure_snapshots (
    campaign_id    UUID PRIMARY KEY REFERENCES campaigns(id) ON DELETE CASCADE,
    snapshot_at    TIMESTAMPTZ NOT NULL,
    computed_until DATE,
    -- Quantos dias a fotografia trouxe (0 = a vazia, que apagou tudo).
    days           INTEGER NOT NULL CHECK (days >= 0)
);

COMMIT;
